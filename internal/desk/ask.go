package desk

// Dialogs is the way to ask the user something. Each function waits for the answer, and
// is called from any goroutine.
type Dialogs interface {
	// Files asks for files of this computer. None is that the user gave up.
	Files(title string) []string
	// Folder asks for a folder of this computer. An empty one is that the user gave up.
	Folder(title string) string
	// Form asks for what its fields are about and tells whether the user accepted.
	// accept is what the button for that says. With none there is nothing to accept: it is
	// only to be read.
	Form(title, accept string, fields ...Field) bool
}

// Field is something a form asks for, or says.
type Field struct {
	Kind  FieldKind
	Label string
	// Value is a pointer to what is asked for: a string, a bool or a number. Choices are
	// the ones there are, if they are not any.
	Value   any
	Choices []string
	Text    string // of a View
	Lines   int    // how tall, of a Memo or a View
}

// FieldKind is what a field is.
type FieldKind int

// The kinds of fields there are.
const (
	FieldInput  FieldKind = iota
	FieldSecret           // it is not shown while it is written
	FieldMemo             // of several lines
	FieldNote             // it asks for nothing
	FieldView             // neither does it: it is a text to read and to copy
)

func input(label string, v any, choices ...string) Field {
	return Field{Kind: FieldInput, Label: label, Value: v, Choices: choices}
}

func secret(label string, v *string) Field {
	return Field{Kind: FieldSecret, Label: label, Value: v}
}

func memo(label string, v *string, lines int) Field {
	return Field{Kind: FieldMemo, Label: label, Value: v, Lines: lines}
}

func note(text string) Field { return Field{Kind: FieldNote, Label: text} }

func toRead(label, text string, lines int) Field {
	return Field{Kind: FieldView, Label: label, Text: text, Lines: lines}
}
