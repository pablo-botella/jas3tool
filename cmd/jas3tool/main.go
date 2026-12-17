// Command jas3tool works with S3-compatible stores from the command line: it lists
// what there is in them, takes it and brings it, copies it, moves it and deletes it.
//
//	jas3tool ls      s3://photos/2026/
//	jas3tool get -r  s3://photos/2026/ pictures
//	jas3tool put     report.pdf s3://docs/
//	jas3tool mv      s3://docs/report.pdf s3://docs/old/
//
// It knows as many stores as there are profiles in its credentials file, and can use
// several at once. What it says is for people by default, and for programs with -json:
// one JSON object on each line.
//
// "jas3tool help" says the rest.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/pablo-botella/jas3tool/internal/hint"
	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

func main() {
	// The commands that write the documentation this program carries, if it is one of
	// them that was asked for.
	if err, done := MkskillSpec.CheckParams(); done {
		return
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "jas3tool:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // the second time, it ends there and then
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// What run ends with. They are part of what programs can count on.
const (
	exitOK          = 0
	exitFailed      = 1
	exitUsage       = 2
	exitInterrupted = 130
)

// command is one of the things the program does.
type command struct {
	name  string
	args  string // what goes after the flags
	about string // in one line
	more  string // what its help says besides
	flags func(*options, *flag.FlagSet)
	// place tells whether the last argument is where the others go; nil is never.
	place func(last string) bool
	files bool // the others are files, and not addresses
	run   func(*app, []string) error
}

// commands are in the order they are explained. It is filled in by init because the
// help, which is one of them, goes over them all.
var commands []*command

func init() {
	commands = []*command{cmdList, cmdStat, cmdDu, cmdCat, cmdGet, cmdPut, cmdCp, cmdMv, cmdRm, cmdUndelete, cmdURL, cmdUploads, cmdProfiles, cmdVersion, cmdHelp}
}

// usageError is something that was asked for wrongly.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

// errReported ends the program as failed, when what failed has already been said.
var errReported = errors.New("something failed")

// app is one run of the program.
type app struct {
	ctx context.Context
	opt options
	in  io.Reader
	out *printer

	mover *transfer.Mover
	match *transfer.Filter

	mu      sync.Mutex
	file    *profiles.File
	clients map[string]*s3client.Client
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	out := newPrinter(stdout, stderr, cancel)
	defer out.close()
	fail := func(err error) int {
		out.close()
		var usage usageError
		switch {
		case errors.Is(context.Cause(ctx), errOutput):
			return exitFailed // there is nobody to say it to
		case ctx.Err() != nil:
			fmt.Fprintln(stderr, "jas3tool: interrupted")
			return exitInterrupted
		case errors.Is(err, errReported):
		case errors.As(err, &usage):
			fmt.Fprintf(stderr, "jas3tool: %v\n", err)
			return exitUsage
		default:
			fmt.Fprintf(stderr, "jas3tool: %v\n", err)
			if h := hint.Of(err); h != "" {
				fmt.Fprintf(stderr, "          %s\n", h)
			}
		}
		return exitFailed
	}

	if len(args) == 0 {
		fmt.Fprint(stderr, overview())
		return exitUsage
	}
	if slices.Contains([]string{"-h", "-help", "--help", "/?"}, args[0]) {
		args[0] = "help"
	}
	if slices.Contains([]string{"-v", "-version", "--version"}, args[0]) {
		args[0] = "version"
	}
	i := slices.IndexFunc(commands, func(c *command) bool { return c.name == args[0] })
	if i < 0 {
		return fail(usagef("there is no command %q: see jas3tool help", args[0]))
	}
	cmd := commands[i]
	a := &app{ctx: ctx, in: stdin, out: out, clients: map[string]*s3client.Client{}}
	fs := cmd.flagSet(&a.opt)
	rest, err := parse(fs, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, cmd.help())
		return exitOK
	}
	if err != nil {
		return fail(usagef("%v: see jas3tool help %s", err, cmd.name))
	}
	out.json, out.quiet = a.opt.json, a.opt.quiet
	if a.match, err = transfer.NewFilter(a.opt.include, a.opt.exclude); err != nil {
		return fail(usageError{err.Error()})
	}
	a.mover, err = transfer.New(transfer.Options{Streams: a.opt.jobs, PartSize: int64(a.opt.partSize), Limit: int64(a.opt.limit)})
	if err != nil {
		return fail(usageError{err.Error()})
	}
	if rest, err = a.moreArguments(rest, cmd); err != nil {
		return fail(err)
	}
	err = cmd.run(a, rest)
	if err == nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err == nil {
		err = out.flush()
	}
	if err != nil {
		var usage usageError
		if errors.As(err, &usage) {
			err = usagef("%v: see jas3tool help %s", err, cmd.name)
		}
		return fail(err)
	}
	return exitOK
}

// parse reads the flags wherever they are, also after the arguments. What comes after
// -- is taken as it is.
func parse(fs *flag.FlagSet, args []string) (rest []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if used := len(args) - fs.NArg(); used > 0 && args[used-1] == "--" {
			return append(rest, fs.Args()...), nil
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func (c *command) flagSet(opt *options) *flag.FlagSet {
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	if c.flags != nil {
		c.flags(opt, fs)
	}
	return fs
}

func (c *command) help() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "jas3tool %s", c.name)
	fs := c.flagSet(new(options))
	has := false
	fs.VisitAll(func(*flag.Flag) { has = true })
	if has {
		sb.WriteString(" [flags]")
	}
	if c.args != "" {
		sb.WriteString(" " + c.args)
	}
	fmt.Fprintf(&sb, "\n\n%s\n", c.about)
	if c.more != "" {
		sb.WriteString("\n" + strings.Trim(c.more, "\n") + "\n")
	}
	if has {
		sb.WriteString("\nFlags, which can go anywhere:\n\n")
		fs.VisitAll(func(f *flag.Flag) {
			value, about := flag.UnquoteUsage(f)
			head := "-" + f.Name
			if value != "" {
				head += " " + value
			}
			lines := strings.Split(about, "\n")
			if len(head) > 20 {
				fmt.Fprintf(&sb, "  %s\n", head)
				head = ""
			}
			for _, line := range lines {
				fmt.Fprintf(&sb, "  %-20s  %s\n", head, line)
				head = ""
			}
		})
	}
	return sb.String()
}

func overview() string {
	var sb strings.Builder
	sb.WriteString("jas3tool works with S3-compatible stores.\n\nUsage: jas3tool <command> [flags] [arguments]\n\n")
	for _, c := range commands {
		fmt.Fprintf(&sb, "  %-9s  %s\n", c.name, c.about)
	}
	sb.WriteString(`
jas3tool help <command> says all about one of them, and there is help about these too:

`)
	for _, t := range topics {
		fmt.Fprintf(&sb, "  %-12s  %s\n", t.name, t.about)
	}
	return sb.String()
}

var cmdHelp = &command{
	name: "help", args: "[command or subject]", about: "say how something is used",
	run: func(a *app, args []string) error {
		if len(args) == 0 {
			a.out.text("%s", overview())
			return nil
		}
		for _, c := range commands {
			if c.name == args[0] {
				a.out.text("%s", c.help())
				return nil
			}
		}
		for _, t := range topics {
			if t.name == args[0] {
				a.out.text("%s", strings.TrimLeft(t.text, "\n"))
				return nil
			}
		}
		return usagef("there is no help about %q", args[0])
	},
}

var cmdVersion = &command{
	name: "version", about: "say which version this is",
	flags: func(o *options, fs *flag.FlagSet) { o.output(fs) },
	run: func(a *app, args []string) error {
		if len(args) > 0 {
			return usagef("version takes no arguments")
		}
		if a.opt.json {
			return a.out.record(struct {
				Type    string `json:"type"`
				Version string `json:"version"`
				Build   string `json:"build"`
			}{"program", MkskillSpec.Version, buildVersion()})
		}
		a.out.text("jas3tool %s (%s)\n", MkskillSpec.Version, buildVersion())
		return nil
	},
}

// buildVersion is what was compiled, as the Go tools know it: the version that was
// installed, or "dev" for what was built from a folder.
func buildVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}
