package main

import (
	"cmp"
	"sync"

	"github.com/pablo-botella/jas3tool/internal/desk"
	dlg "github.com/pablo-botella/quevu-dlg"
)

// dialogs asks what the desk has to ask, with the forms of quevu-dlg and the pickers of
// the system. What is only a yes or a no, or one of a few, the page asks by itself.
type dialogs struct {
	p *program
	// The words of the buttons are of the whole package, and a form takes them when it
	// opens: whoever changes them opens the next form before anybody else does.
	mu sync.Mutex
}

// Files is the one of [desk.Dialogs].
func (a *dialogs) Files(title string) []string {
	paths, ok := dlg.PickFiles(a.p.w, title).Wait()
	if !ok {
		return nil
	}
	return paths
}

// Folder is the one of [desk.Dialogs].
func (a *dialogs) Folder(title string) string {
	path, _ := dlg.PickFolder(a.p.w, title).Wait()
	return path
}

// Form is the one of [desk.Dialogs]. What the page asked for is done in the page, so it
// is where the user goes back to.
func (a *dialogs) Form(title, accept string, fields ...desk.Field) bool {
	return a.form(title, accept, a.p.page.Select, fieldsOf(fields)...) && accept != ""
}

// form opens a form in a tab of the window and waits for it. accept is what the button
// that accepts it says: with none, there is nothing to accept and any of its buttons
// closes it. back, if there is one, brings to the front what the user was at.
func (a *dialogs) form(title, accept string, back func(), fields ...dlg.Field) bool {
	a.mu.Lock()
	dlg.SetText(dlg.TextOK, cmp.Or(accept, "OK"))
	f := dlg.Form(a.p.w, title, fields...)
	a.mu.Unlock()
	ok := f.Wait()
	if back != nil {
		back()
	}
	return ok
}

// tell shows something to be read.
func (a *dialogs) tell(title, said string) {
	a.form(title, "", nil, note(said))
}

// note is a text across a form.
func note(text string) dlg.Field { return dlg.Note(text) }

// fieldsOf makes the fields of a form out of the ones of the desk.
func fieldsOf(fields []desk.Field) []dlg.Field {
	out := make([]dlg.Field, 0, len(fields))
	for _, f := range fields {
		switch f.Kind {
		case desk.FieldInput:
			out = append(out, dlg.Input(f.Label, f.Value, f.Choices...))
		case desk.FieldSecret:
			out = append(out, dlg.Password(f.Label, f.Value.(*string)))
		case desk.FieldMemo:
			out = append(out, dlg.Memo(f.Label, f.Value.(*string), f.Lines))
		case desk.FieldNote:
			if f.Label != "" {
				out = append(out, dlg.Note(f.Label))
			}
		case desk.FieldView:
			out = append(out, dlg.View(f.Label, f.Text, f.Lines))
		}
	}
	return out
}
