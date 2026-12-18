package main

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/pablo-botella/jas3tool/internal/desk"
	dlg "github.com/pablo-botella/quevu-dlg"
)

// menus puts the menus on the window. What they do in the page, the page does: they ask
// it for its commands by their names, as its keys and its buttons do, and it says so if
// one cannot be done where it is.
func (p *program) menus() {
	page := func(name string) func() {
		return func() {
			p.page.Select()
			p.page.Eval("run(" + strconv.Quote(name) + ")")
		}
	}
	order := func(what string) func() {
		return func() {
			if err := p.desk.Order(context.Background(), "", what, 0); err != nil {
				p.ask.tell("Transfers", sentence(err))
			}
		}
	}
	log := func(name string) func() { return func() { p.logs.choose(name) } }

	m := p.w.Menu("&Store")
	m.Add("&Add a store…", page("add-store"))
	m.Add("&Change this store…", page("edit-store"))
	m.Add("&Remove this store…", page("remove-store"))
	m.Separator()
	m.Add("Add a &bucket…", page("add-bucket"))
	m.Separator()
	m.Add("&Settings…", page("settings"))
	m.Separator()
	m.Add("&Quit", p.close)

	m = p.w.Menu("&Go")
	m.Add("&Back\tAlt+Left", page("back"))
	m.Add("&Forward\tAlt+Right", page("forward"))
	m.Add("&Up\tAlt+Up", page("up"))
	m.Add("&Read again\tF5", page("refresh"))
	m.Separator()
	m.Add("&Type an address…\tCtrl+L", page("address"))
	m.Add("F&ilter\tCtrl+F", page("filter"))
	m.Separator()
	m.Add("Include &subfolders", page("flat"))
	m.Add("Show &deleted", page("deleted"))
	m.Add("D&etails\tAlt+Enter", page("details"))

	m = p.w.Menu("&Object")
	m.Add("&Open\tEnter", page("open"))
	m.Add("&Download…", page("download"))
	m.Add("&Upload files…\tCtrl+U", page("upload-files"))
	m.Add("Upload a fo&lder…", page("upload-folder"))
	m.Add("&New folder…\tCtrl+Shift+N", page("new-folder"))
	m.Separator()
	m.Add("&Copy\tCtrl+C", page("copy"))
	m.Add("Cu&t\tCtrl+X", page("cut"))
	m.Add("&Paste\tCtrl+V", page("paste"))
	m.Add("Rena&me…\tF2", page("rename"))
	m.Add("&Headers…", page("headers"))
	m.Add("&Bring back", page("undelete"))
	m.Add("D&elete…\tDel", page("delete"))
	m.Separator()
	m.Add("Copy the &address", page("copy-address"))
	m.Add("Copy a lin&k", page("copy-link"))
	m.Separator()
	m.Add("Add up &what is in it", page("weigh"))
	m.Add("Add up e&very folder", page("weigh-all"))
	m.Add("Un&finished uploads…", page("unfinished"))
	m.Separator()
	m.Add("Mark a&ll\tCtrl+A", page("mark-all"))
	m.Add("Mark &none\tEsc", page("mark-none"))
	m.Add("Mark the othe&rs", page("mark-rest"))

	m = p.w.Menu("&Transfers")
	m.Add("&Show the transfers", p.work.show)
	m.Separator()
	m.Add("&Pause all", order(desk.Pause))
	m.Add("&Go on with all", order(desk.Resume))
	m.Add("&Clear the finished", order(desk.Clear))
	m.Separator()
	for _, l := range p.desk.Activity().Lines {
		m.Add("Log of the "+l.Title, log(l.Name))
	}

	m = p.w.Menu("&Help")
	m.Add("&Keys", p.keys)
	m.Add("&Where things are", p.where)
	m.Separator()
	m.Add("&About jas3gui", p.about)
}

// keys tells the keys of the page. The letters of the form are not all as wide, so nothing
// is put in columns.
func (p *program) keys() {
	p.ask.form("Keys", "", p.page.Select, dlg.View("In the list of objects", `Enter: open
Backspace or Alt+Up: go up
Alt+Left and Alt+Right: go back, and forward again
F5 or Ctrl+R: read again
Ctrl+L or F6: type an address
Ctrl+F: filter what is shown
Alt+Enter: show or hide the details
Ctrl+U: upload files
Ctrl+Shift+N: make a folder
Ctrl+C and Ctrl+X: copy, or cut, what is marked
Ctrl+V: paste it here
F2: rename
Del: delete
Ctrl+A: mark all
Esc: mark none, or take the filter away
Shift and the arrows: mark from where the cursor was
The menu key: what can be done with what is marked
Letters: go to what begins with them`, 18))
}

// where tells where the program keeps things.
func (p *program) where() {
	p.ask.form("Where things are", "", nil, dlg.View("Folders and files", "The stores and their keys:\n    "+p.opt.credentials+
		"\nThe work, the settings and what the page remembers:\n    "+p.opt.state+
		"\nThe logs, a file a month:\n    "+filepath.Join(p.opt.state, "logs"), 6),
		note("The file of the stores is the same as jas3tool's. "+envCredentials+" and "+envState+", or -credentials and -state, say others."))
}

// about tells what the program is.
func (p *program) about() {
	p.ask.tell("About jas3gui", "jas3gui "+version()+"\n\nJust Another S3 Tool, for S3-compatible stores, in a window. MIT license.\n\n"+
		"The window is made with quevu, and the page of the objects with closure-ui (MIT license).")
}
