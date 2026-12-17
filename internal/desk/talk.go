package desk

import (
	"context"
	"crypto/rand"
	"slices"
)

// talk is something that is being done and may have something to ask on its way. What is a
// yes or a no, or one of a few, is asked by the page itself; the rest goes to a dialog of
// the window.
type talk struct {
	Dialogs
	ctx     context.Context
	stop    context.CancelFunc
	asks    chan question
	answers chan reply
	ends    chan outcomeOf
}

type outcomeOf struct {
	result
	err error
}

// question is what the page has to ask.
type question struct {
	Talk    string   `json:"talk"`
	Title   string   `json:"title"`
	Accept  string   `json:"accept,omitempty"` // with none there is nothing to accept: it is only to be read
	Said    []saying `json:"said"`
	About   string   `json:"about,omitempty"` // what the choices are about
	Choices []string `json:"choices,omitempty"`
	Choice  string   `json:"choice,omitempty"` // the one that goes first
}

// saying is something to be read: a paragraph or, if it has a name, a text apart.
type saying struct {
	Name string `json:"name,omitempty"`
	Text string `json:"text"`
}

// reply is what the user says to a question.
type reply struct {
	Talk   string `json:"talk"`
	Yes    bool   `json:"yes"`
	Choice string `json:"choice"`
}

// Form is the one of Dialogs.
func (t *talk) Form(title, accept string, fields ...Field) bool {
	q := question{Title: title, Accept: accept, Said: []saying{}}
	var choice *string
	for _, f := range fields {
		v, isText := f.Value.(*string)
		switch {
		case f.Kind == FieldNote:
			q.Said = append(q.Said, saying{Text: f.Label})
		case f.Kind == FieldView:
			q.Said = append(q.Said, saying{f.Label, f.Text})
		case f.Kind == FieldInput && len(f.Choices) > 0 && isText && choice == nil:
			choice, q.About, q.Choices, q.Choice = v, f.Label, f.Choices, *v
		default:
			return t.Dialogs.Form(title, accept, fields...)
		}
	}
	select {
	case t.asks <- q:
	case <-t.ctx.Done():
		return false
	}
	select {
	case r := <-t.answers:
		if r.Yes && choice != nil && slices.Contains(q.Choices, r.Choice) {
			*choice = r.Choice
		}
		return r.Yes
	case <-t.ctx.Done():
		return false
	}
}

// begin does what the page asks for. It returns when it is done, or when there is
// something to ask: then it goes on with [Desk.reply].
func (d *Desk) begin(ctx context.Context, name string, r request) (result, error) {
	t := &talk{Dialogs: d.opt.Ask, asks: make(chan question), answers: make(chan reply), ends: make(chan outcomeOf, 1)}
	t.ctx, t.stop = context.WithCancel(d.ctx)
	r.ask = t
	go func() { // it can have a dialog open when the desk is closed, so nobody waits for it
		defer t.stop()
		res, err := d.act(t.ctx, name, r)
		t.ends <- outcomeOf{res, err}
	}()
	return d.listen(ctx, t)
}

// reply gives an answer to who asked a question, and goes on.
func (d *Desk) reply(ctx context.Context, r reply) (result, error) {
	d.mu.Lock()
	t := d.talks[r.Talk]
	delete(d.talks, r.Talk)
	d.mu.Unlock()
	if t == nil {
		return result{}, badRequest("nobody is waiting for that answer")
	}
	select {
	case t.answers <- r:
	case <-t.ctx.Done():
		return result{}, context.Cause(t.ctx)
	}
	return d.listen(ctx, t)
}

// listen waits for the end, or for a question.
func (d *Desk) listen(ctx context.Context, t *talk) (result, error) {
	select {
	case q := <-t.asks:
		q.Talk = rand.Text()
		d.mu.Lock()
		d.talks[q.Talk] = t
		d.mu.Unlock()
		return result{Ask: &q}, nil
	case o := <-t.ends:
		return o.result, o.err
	case <-ctx.Done(): // the page that asked for it is not there
		t.stop()
		return result{}, ctx.Err()
	}
}
