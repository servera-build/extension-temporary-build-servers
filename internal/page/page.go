// Package page is what an extension can say on a page: the vocabulary of level 1. Servera draws it; nothing
// here says how it looks. What Servera checks is in internal/extui, which the tests here use too.
package page

import (
	"strings"
	"time"
	"unicode"
)

// Page is what goes to PUT /pages/{page}; "home" is the first one.
type Page struct {
	Title   string            `json:"title,omitempty"` // none on "home"
	Under   string            `json:"under,omitempty"`
	State   *State            `json:"state,omitempty"`
	Main    string            `json:"main,omitempty"`
	Menu    []string          `json:"menu,omitempty"`
	Blocks  []Block           `json:"blocks"`
	Actions map[string]Action `json:"actions,omitempty"`
}

type State struct {
	Is   string `json:"is"` // fine, working, waiting, broken or off
	Text string `json:"text"`
	Note string `json:"note,omitempty"`
}

type Block struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"` // rows, figures, chart or log
	Title string `json:"title,omitempty"`

	Rows  []Row  `json:"rows,omitempty"`
	Add   string `json:"add,omitempty"`
	Empty string `json:"empty,omitempty"`

	Unit   string     `json:"unit,omitempty"`
	From   *time.Time `json:"from,omitempty"`
	Step   int        `json:"step,omitempty"`
	Series []Series   `json:"series,omitempty"`

	Lines []string `json:"lines,omitempty"`
}

// Row has words in Title and Value, or what Service, Count and Time make.
type Row struct {
	ID    string            `json:"id"`
	Title any               `json:"title"`
	State string            `json:"state,omitempty"`
	Note  string            `json:"note,omitempty"`
	Value any               `json:"value,omitempty"`
	Opens map[string]string `json:"opens,omitempty"` // page, service, deployment, project or link
	Press string            `json:"press,omitempty"`
	Menu  []string          `json:"menu,omitempty"`
}

type Series struct {
	Name   string     `json:"name"`
	Values []*float64 `json:"values"` // nil where nothing was measured
}

type Action struct {
	Label   string  `json:"label"`
	Submit  string  `json:"submit,omitempty"`
	Confirm string  `json:"confirm,omitempty"`
	Danger  bool    `json:"danger,omitempty"`
	Fields  []Field `json:"fields,omitempty"`
}

type Field struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"` // text, lines, number, switch or choice
	Label    string   `json:"label"`
	Required bool     `json:"required,omitempty"`
	Value    any      `json:"value,omitempty"` // what it starts with
	Options  []Option `json:"options,omitempty"`
}

type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func Service(id string) any                   { return map[string]string{"service": id} }
func Count(n int) any                         { return map[string]int{"count": n} }
func Moment(t time.Time) any                  { return map[string]string{"time": t.UTC().Format(time.RFC3339)} }
func Opens(kind, id string) map[string]string { return map[string]string{kind: id} }

// Plain makes one line of at most n letters from words that come from elsewhere: a page is refused for
// control characters and for those that turn the direction of a text.
func Plain(s string, n int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return ' '
		}
		return visible(r)
	}, s)), " ")
	return Cut(s, n)
}

// Line is Plain for a line of a log: its spaces and tabs stay.
func Line(s string, n int) string {
	return Cut(strings.TrimRight(strings.Map(func(r rune) rune {
		if r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)) {
			return -1
		}
		return visible(r)
	}, s), " \t"), n)
}

func visible(r rune) rune {
	if r != unicode.ReplacementChar && unicode.Is(unicode.Cf, r) && r != '\u200d' {
		return -1
	}
	return r
}

func Cut(s string, n int) string {
	s = strings.ToValidUTF8(s, "\ufffd")
	if len(s) <= n {
		return s
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
