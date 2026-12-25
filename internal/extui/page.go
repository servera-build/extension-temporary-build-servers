// Package extui is the vocabulary of an extension's pages (ADR 0129): what an extension may send, how
// it is checked, and what the dashboard and the apps get to draw. An extension says what a thing
// means; nothing here has a colour, a size or a place, and nothing may be added that has.
package extui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Level is the newest vocabulary. It only grows: see lower.go for what older apps get.
const Level = 1

// The limits of a page. They may rise and never fall.
const (
	MaxPage     = 64 << 10
	maxBlocks   = 12
	maxRows     = 100 // of a block
	maxPageRows = 200
	maxTitle    = 200
	maxLabel    = 40
	maxText     = 160
	maxFigures  = 4
	maxSeries   = 8
	maxPoints   = 500
	maxLines    = 200
	maxLine     = 400
	maxActions  = 30
	maxFields   = 8
	maxOptions  = 50
	maxMenu     = 8
	maxAnswer   = 10_000
)

// Page is what an extension sends (PUT /pages/{page}). "home" is its first page and has no title: it is
// the extension's name.
type Page struct {
	Title string `json:"title,omitempty"`
	// Under is the page that Back leads to; "home" when it says nothing.
	Under   string            `json:"under,omitempty"`
	State   *State            `json:"state,omitempty"`
	Main    string            `json:"main,omitempty"` // the action of its one main button
	Menu    []string          `json:"menu,omitempty"`
	Blocks  []Block           `json:"blocks"`
	Actions map[string]Action `json:"actions,omitempty"`
}

// State is how something is. Text and Note stand beside it at the head of a page.
type State struct {
	Is   string `json:"is"` // fine, working, waiting, broken or off
	Text string `json:"text"`
	Note string `json:"note,omitempty"`
}

// Block is one of the four kinds; the fields of the others are refused.
type Block struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`

	Rows  []Row  `json:"rows,omitempty"`  // rows
	Add   string `json:"add,omitempty"`   // rows: the action that adds one
	Empty string `json:"empty,omitempty"` // rows: said when there is none

	Items []Figure `json:"items,omitempty"` // figures

	Unit   string     `json:"unit,omitempty"` // chart: count, bytes, percent or seconds
	From   *time.Time `json:"from,omitempty"`
	Step   int        `json:"step,omitempty"` // seconds between two values
	Series []Series   `json:"series,omitempty"`

	Lines []string `json:"lines,omitempty"` // log: plain text
}

type Row struct {
	ID    string   `json:"id"`
	Title Text     `json:"title"`
	State string   `json:"state,omitempty"`
	Note  string   `json:"note,omitempty"`
	Value *Value   `json:"value,omitempty"`
	Opens *Place   `json:"opens,omitempty"`
	Press string   `json:"press,omitempty"` // the action of its button
	Menu  []string `json:"menu,omitempty"`
}

type Figure struct {
	Label string `json:"label"`
	Value Value  `json:"value"`
}

type Series struct {
	Name   string     `json:"name"`
	Values []*float64 `json:"values" nullable:"false"` // null is a gap
}

// Text is words of the extension, or the name of a service or project, which Servera fills in: it then
// follows when that is renamed.
type Text struct {
	Plain   string
	Service *uuid.UUID
	Project *uuid.UUID
}

type textObject struct {
	Service *uuid.UUID `json:"service,omitempty"`
	Project *uuid.UUID `json:"project,omitempty"`
}

func (t Text) MarshalJSON() ([]byte, error) {
	if t.Service == nil && t.Project == nil {
		return json.Marshal(t.Plain)
	}
	return json.Marshal(textObject{t.Service, t.Project})
}

func (t *Text) UnmarshalJSON(b []byte) error {
	*t = Text{}
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &t.Plain)
	}
	var o textObject
	if err := strict(b, &o); err != nil {
		return err
	}
	if (o.Service == nil) == (o.Project == nil) {
		return errors.New(`must be words, {"service": id} or {"project": id}`)
	}
	t.Service, t.Project = o.Service, o.Project
	return nil
}

// Value is words, or a number or moment with its kind: Servera writes it out, the same everywhere.
type Value struct {
	Text
	Kind   string // count, bytes, percent, uptime, seconds, money or time
	Number float64
	Time   time.Time
	Unit   string // the currency of money
}

var numbers = []string{"count", "bytes", "percent", "uptime", "seconds", "money"}

func (v Value) MarshalJSON() ([]byte, error) {
	switch v.Kind {
	case "":
		return v.Text.MarshalJSON()
	case "time":
		return json.Marshal(map[string]any{"time": v.Time.UTC().Format(time.RFC3339)})
	case "money":
		return json.Marshal(map[string]any{"money": v.Number, "currency": v.Unit})
	}
	return json.Marshal(map[string]any{v.Kind: v.Number})
}

func (v *Value) UnmarshalJSON(b []byte) error {
	*v = Value{}
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &v.Plain)
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(b, &o); err != nil {
		return errors.New("must be words or an object such as {\"count\": 3}")
	}
	if raw, ok := o["currency"]; ok {
		if err := json.Unmarshal(raw, &v.Unit); err != nil || !currency.MatchString(v.Unit) || o["money"] == nil {
			return errors.New(`"currency" must be three capitals beside "money"`)
		}
		delete(o, "currency")
	}
	if len(o) != 1 {
		return errors.New("must have exactly one kind")
	}
	for kind, raw := range o {
		switch {
		case kind == "service" || kind == "project":
			return v.Text.UnmarshalJSON(b)
		case kind == "time":
			v.Kind = kind
			if err := json.Unmarshal(raw, &v.Time); err != nil {
				return errors.New(`"time" must be like 2026-12-25T13:40:00Z`)
			}
		case slices.Contains(numbers, kind):
			v.Kind = kind
			if err := json.Unmarshal(raw, &v.Number); err != nil || string(raw) == "null" {
				return fmt.Errorf("%q must be a number", kind)
			}
			if err := numberFits(kind, v.Number); err != nil {
				return err
			}
			if kind == "money" && v.Unit == "" {
				return errors.New(`"money" needs a "currency"`)
			}
		default:
			return fmt.Errorf("%q is no kind of value", kind)
		}
	}
	return nil
}

func numberFits(kind string, n float64) error {
	switch {
	case math.Abs(n) > 1e15:
		return fmt.Errorf("%q is too large", kind)
	case kind != "money" && kind != "percent" && n < 0:
		return fmt.Errorf("%q cannot be negative", kind)
	case kind == "uptime" && n > 100:
		return errors.New(`"uptime" is at most 100`)
	case kind == "count" && n != math.Trunc(n):
		return errors.New(`"count" must be a whole number`)
	}
	return nil
}

// Place is where a row leads: exactly one of these.
type Place struct {
	Page       string     `json:"page,omitempty"`
	Service    *uuid.UUID `json:"service,omitempty"`
	Deployment *uuid.UUID `json:"deployment,omitempty"`
	Project    *uuid.UUID `json:"project,omitempty"`
	Link       string     `json:"link,omitempty"`
}

// Action is a button. With fields or a question it opens a dialog first; its label then ends in "…",
// which Servera adds.
type Action struct {
	Label   string  `json:"label"`
	Submit  string  `json:"submit,omitempty"`  // the button of its dialog; the label when empty
	Confirm string  `json:"confirm,omitempty"` // what will happen, asked first
	Danger  bool    `json:"danger,omitempty"`  // it cannot be undone; needs Confirm
	Fields  []Field `json:"fields,omitempty"`
}

// Field is a question of a dialog. There is none for a secret, on purpose: those are settings.
type Field struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"` // text, lines, number, switch or choice
	Label    string   `json:"label"`
	Required bool     `json:"required,omitempty"`
	Value    any      `json:"value,omitempty"`   // what it starts with
	Max      int      `json:"max,omitempty"`     // letters of text and lines
	Least    *float64 `json:"least,omitempty"`   // number
	Most     *float64 `json:"most,omitempty"`    // number
	Options  []Option `json:"options,omitempty"` // choice
}

type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Rules are what an installation allows a page beyond its own shape.
type Rules struct {
	// Links are the hosts a page may lead to: those named at installing, and the extension's own.
	Links []string
}

// Problem is what is wrong with a page, and where: blocks[2].rows[0].value.
type Problem struct{ Path, Says string }

func (p *Problem) Error() string {
	if p.Path == "" {
		return p.Says
	}
	return p.Path + ": " + p.Says
}

func bad(path, format string, args ...any) error { return &Problem{path, fmt.Sprintf(format, args...)} }

var (
	pageID   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	itemID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,79}$`)
	currency = regexp.MustCompile(`^[A-Z]{3}$`)
	states   = []string{"fine", "working", "waiting", "broken", "off"}
	kinds    = []string{"text", "lines", "number", "switch", "choice"}
)

// PageID says whether a page may have this name.
func PageID(id string) bool { return pageID.MatchString(id) }

// Words checks a text of an extension that is shown outside of its pages, by the same rules: plain, on one
// line, at most so many letters.
func Words(at, s string, most int, needed bool) error { return said(at, s, most, needed) }

func strict(b []byte, to any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(to); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("something follows after the end")
	}
	return nil
}

// Parse reads and checks the page an extension sent under the name id.
func Parse(id string, b []byte, rules Rules) (*Page, error) {
	if !PageID(id) {
		return nil, bad("", "a page's name is at most 80 of a-z, 0-9, dot, dash and underscore")
	}
	if len(b) > MaxPage {
		return nil, bad("", "a page is at most %d KB", MaxPage>>10)
	}
	if !utf8.Valid(b) {
		return nil, bad("", "a page must be UTF-8")
	}
	// Blocks and rows are read one by one, so that a mistake is said with its place.
	var outer struct {
		Page
		Blocks []json.RawMessage `json:"blocks"`
	}
	if err := strict(b, &outer); err != nil {
		return nil, bad("", "%s", err)
	}
	p := outer.Page
	p.Blocks = make([]Block, 0, len(outer.Blocks))
	for i, raw := range outer.Blocks {
		at := fmt.Sprintf("blocks[%d]", i)
		type plain Block
		var block struct {
			plain
			Rows []json.RawMessage `json:"rows"`
		}
		if err := strict(raw, &block); err != nil {
			return nil, bad(at, "%s", err)
		}
		if block.Rows != nil {
			block.plain.Rows = make([]Row, len(block.Rows))
		}
		for j, raw := range block.Rows {
			if err := strict(raw, &block.plain.Rows[j]); err != nil {
				return nil, bad(fmt.Sprintf("%s.rows[%d]", at, j), "%s", err)
			}
		}
		p.Blocks = append(p.Blocks, Block(block.plain))
	}
	c := checker{page: &p, rules: rules, used: map[string]bool{}}
	return &p, c.check(id)
}

type checker struct {
	page  *Page
	rules Rules
	used  map[string]bool // actions that a button leads to
}

func (c *checker) check(id string) error {
	p := c.page
	if id == "home" && (p.Title != "" || p.Under != "") {
		return bad("title", `"home" has no title and is under nothing: it is the extension's own page`)
	}
	if id != "home" {
		if err := said("title", p.Title, maxTitle, true); err != nil {
			return err
		}
		if p.Under != "" && (!PageID(p.Under) || p.Under == id) {
			return bad("under", "must name another page")
		}
	}
	if s := p.State; s != nil {
		if !slices.Contains(states, s.Is) {
			return bad("state.is", "must be one of %s", strings.Join(states, ", "))
		}
		if err := first(said("state.text", s.Text, 80, id == "home"), said("state.note", s.Note, 80, false)); err != nil {
			return err
		}
	}
	if err := c.actions(); err != nil {
		return err
	}
	if p.Main != "" {
		if err := c.button("main", p.Main); err != nil {
			return err
		}
	}
	if err := c.menu("menu", p.Menu); err != nil {
		return err
	}
	if slices.Contains(p.Menu, p.Main) && p.Main != "" {
		return bad("menu", "holds the main button again")
	}
	if len(p.Blocks) > maxBlocks {
		return bad("blocks", "at most %d", maxBlocks)
	}
	ids, rows := map[string]bool{}, 0
	for i := range p.Blocks {
		b, at := &p.Blocks[i], fmt.Sprintf("blocks[%d]", i)
		if !itemID.MatchString(b.ID) || ids[b.ID] {
			return bad(at+".id", "must be there, and no other block may have the same")
		}
		ids[b.ID] = true
		if err := first(said(at+".title", b.Title, 80, false), c.block(at, b)); err != nil {
			return err
		}
		if rows += len(b.Rows); rows > maxPageRows {
			return bad(at+".rows", "at most %d rows on a page", maxPageRows)
		}
	}
	for name := range p.Actions {
		if !c.used[name] {
			return bad("actions."+name, "no button leads to it")
		}
	}
	return nil
}

func (c *checker) block(at string, b *Block) error {
	rowsOnly := b.Rows != nil || b.Add != "" || b.Empty != ""
	chartOnly := b.Unit != "" || b.From != nil || b.Step != 0 || b.Series != nil
	if rowsOnly && b.Kind != "rows" || b.Items != nil && b.Kind != "figures" || chartOnly && b.Kind != "chart" || b.Lines != nil && b.Kind != "log" {
		return bad(at, "has a field that a block of the kind %q does not have", b.Kind)
	}
	switch b.Kind {
	case "rows":
		return c.rows(at, b)
	case "figures":
		if len(b.Items) == 0 || len(b.Items) > maxFigures {
			return bad(at+".items", "must be 1 to %d", maxFigures)
		}
		for i, f := range b.Items {
			at := fmt.Sprintf("%s.items[%d]", at, i)
			if err := first(said(at+".label", f.Label, maxLabel, true), value(at+".value", &f.Value)); err != nil {
				return err
			}
		}
	case "chart":
		return chart(at, b)
	case "log":
		if len(b.Lines) == 0 || len(b.Lines) > maxLines {
			return bad(at+".lines", "must be 1 to %d", maxLines)
		}
		for i, l := range b.Lines {
			if utf8.RuneCountInString(l) > maxLine || strings.ContainsFunc(l, func(r rune) bool { return r != '\t' && unwanted(r) }) {
				return bad(fmt.Sprintf("%s.lines[%d]", at, i), "must be one line of plain text, at most %d letters", maxLine)
			}
		}
	default:
		return bad(at+".kind", "%q is no kind of block: rows, figures, chart or log", b.Kind)
	}
	return nil
}

func (c *checker) rows(at string, b *Block) error {
	if len(b.Rows) > maxRows {
		return bad(at+".rows", "at most %d", maxRows)
	}
	if err := said(at+".empty", b.Empty, 80, false); err != nil {
		return err
	}
	if b.Add != "" {
		if err := c.button(at+".add", b.Add); err != nil {
			return err
		}
	}
	ids := map[string]bool{}
	for i := range b.Rows {
		r, at := &b.Rows[i], fmt.Sprintf("%s.rows[%d]", at, i)
		if !itemID.MatchString(r.ID) || ids[r.ID] {
			return bad(at+".id", "must be there, and no other row of the block may have the same")
		}
		ids[r.ID] = true
		if r.Title.Service == nil && r.Title.Project == nil {
			if err := said(at+".title", r.Title.Plain, maxTitle, true); err != nil {
				return err
			}
		}
		if r.State != "" && !slices.Contains(states, r.State) {
			return bad(at+".state", "must be one of %s", strings.Join(states, ", "))
		}
		if err := said(at+".note", r.Note, maxText, false); err != nil {
			return err
		}
		if r.Value != nil {
			if err := value(at+".value", r.Value); err != nil {
				return err
			}
		}
		if r.Opens != nil && r.Press != "" {
			return bad(at, "either leads somewhere or has a button")
		}
		if r.Opens != nil {
			if err := c.place(at+".opens", r.Opens); err != nil {
				return err
			}
		}
		if r.Press != "" {
			if err := c.button(at+".press", r.Press); err != nil {
				return err
			}
		}
		if err := c.menu(at+".menu", r.Menu); err != nil {
			return err
		}
	}
	return nil
}

func chart(at string, b *Block) error {
	if err := said(at+".title", b.Title, 80, true); err != nil {
		return err
	}
	if !slices.Contains([]string{"count", "bytes", "percent", "seconds"}, b.Unit) {
		return bad(at+".unit", "must be count, bytes, percent or seconds")
	}
	if b.From == nil || b.Step < 1 || b.Step > 7*86400 {
		return bad(at, `needs "from" and a "step" of seconds, at most a week`)
	}
	if len(b.Series) == 0 || len(b.Series) > maxSeries {
		return bad(at+".series", "must be 1 to %d", maxSeries)
	}
	names := map[string]bool{}
	for i, s := range b.Series {
		at := fmt.Sprintf("%s.series[%d]", at, i)
		if err := said(at+".name", s.Name, maxLabel, true); err != nil {
			return err
		}
		if names[s.Name] {
			return bad(at+".name", "two lines have the same name")
		}
		names[s.Name] = true
		if n := len(s.Values); n == 0 || n > maxPoints || n != len(b.Series[0].Values) {
			return bad(at+".values", "must be 1 to %d, and as many for every line", maxPoints)
		}
		for j, v := range s.Values {
			if v != nil && (*v < 0 || *v > 1e15) {
				return bad(fmt.Sprintf("%s.values[%d]", at, j), "must be null or a number from 0")
			}
		}
	}
	return nil
}

func (c *checker) place(at string, p *Place) error {
	n := 0
	for _, is := range []bool{p.Page != "", p.Service != nil, p.Deployment != nil, p.Project != nil, p.Link != ""} {
		if is {
			n++
		}
	}
	if n != 1 {
		return bad(at, "must be exactly one of page, service, deployment, project and link")
	}
	if p.Page != "" && !PageID(p.Page) {
		return bad(at+".page", "is no name of a page")
	}
	if p.Link != "" {
		return c.link(at+".link", p.Link)
	}
	return nil
}

func (c *checker) link(at, link string) error {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(link) > 2000 || strings.ContainsFunc(link, unwanted) {
		return bad(at, "must be an https address")
	}
	if !slices.Contains(c.rules.Links, strings.ToLower(u.Host)) {
		return bad(at, `%s is not among the "links" of the extension's file`, u.Host)
	}
	return nil
}

func (c *checker) menu(at string, names []string) error {
	if len(names) > maxMenu {
		return bad(at, "at most %d", maxMenu)
	}
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			return bad(at, "holds %q twice", name)
		}
		if err := c.button(fmt.Sprintf("%s[%d]", at, i), name); err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) button(at, name string) error {
	if _, ok := c.page.Actions[name]; !ok {
		return bad(at, "there is no action %q", name)
	}
	c.used[name] = true
	return nil
}

func (c *checker) actions() error {
	if len(c.page.Actions) > maxActions {
		return bad("actions", "at most %d", maxActions)
	}
	for name, a := range c.page.Actions {
		at := "actions." + name
		if !itemID.MatchString(name) {
			return bad("actions", "%q is no name of an action", name)
		}
		if err := first(said(at+".label", a.Label, maxLabel, true), said(at+".submit", a.Submit, maxLabel, false), said(at+".confirm", a.Confirm, 300, false)); err != nil {
			return err
		}
		if strings.HasSuffix(a.Label, "…") || strings.HasSuffix(a.Label, "...") {
			return bad(at+".label", "goes without the dots: Servera adds them where a dialog opens")
		}
		if a.Danger && a.Confirm == "" {
			return bad(at, `with "danger" it needs a "confirm" that says what will happen`)
		}
		if a.Submit != "" && a.Confirm == "" && len(a.Fields) == 0 {
			return bad(at+".submit", "there is no dialog for it")
		}
		if len(a.Fields) > maxFields {
			return bad(at+".fields", "at most %d", maxFields)
		}
		ids := map[string]bool{}
		for i := range a.Fields {
			f, at := &a.Fields[i], fmt.Sprintf("%s.fields[%d]", at, i)
			if !itemID.MatchString(f.ID) || ids[f.ID] {
				return bad(at+".id", "must be there, and no other field may have the same")
			}
			ids[f.ID] = true
			if err := field(at, f); err != nil {
				return err
			}
		}
	}
	return nil
}

func field(at string, f *Field) error {
	if !slices.Contains(kinds, f.Kind) {
		return bad(at+".kind", "must be one of %s", strings.Join(kinds, ", "))
	}
	if err := said(at+".label", f.Label, 60, true); err != nil {
		return err
	}
	text := f.Kind == "text" || f.Kind == "lines"
	if f.Max != 0 && (!text || f.Max < 1 || f.Max > maxAnswer) {
		return bad(at+".max", "is for text and lines, at most %d", maxAnswer)
	}
	if (f.Least != nil || f.Most != nil) && f.Kind != "number" || f.Least != nil && f.Most != nil && *f.Least > *f.Most {
		return bad(at, `"least" and "most" are for a number, the smaller first`)
	}
	if (f.Kind == "choice") != (len(f.Options) > 0) || len(f.Options) > maxOptions {
		return bad(at+".options", "a choice, and only that, needs 1 to %d", maxOptions)
	}
	if f.Kind == "switch" && f.Required {
		return bad(at+".required", "a switch is always answered")
	}
	seen := map[string]bool{}
	for i, o := range f.Options {
		at := fmt.Sprintf("%s.options[%d]", at, i)
		if o.Value == "" || len(o.Value) > 200 || seen[o.Value] {
			return bad(at+".value", "must be there, and only once")
		}
		seen[o.Value] = true
		if err := said(at+".label", o.Label, 80, true); err != nil {
			return err
		}
	}
	if f.Value != nil {
		if says := f.answer(f.Value); says != "" {
			return bad(at+".value", "%s", says)
		}
	}
	return nil
}

// answer checks one answer, or the value a field starts with; what it says is shown to the person.
func (f *Field) answer(v any) string {
	switch f.Kind {
	case "switch":
		if _, ok := v.(bool); !ok {
			return "Must be on or off"
		}
	case "number":
		n, ok := v.(float64)
		switch {
		case !ok || math.IsNaN(n) || math.IsInf(n, 0):
			return "Must be a number"
		case f.Least != nil && n < *f.Least:
			return "At least " + plain(*f.Least)
		case f.Most != nil && n > *f.Most:
			return "At most " + plain(*f.Most)
		}
	default:
		s, ok := v.(string)
		if !ok {
			return "Must be text"
		}
		if f.Kind == "choice" {
			if !slices.ContainsFunc(f.Options, func(o Option) bool { return o.Value == s }) {
				return "Choose one of the list"
			}
			return ""
		}
		most := f.Max
		if most == 0 {
			most = map[string]int{"text": 200, "lines": maxAnswer}[f.Kind]
		}
		if utf8.RuneCountInString(s) > most {
			return "At most " + plain(float64(most)) + " letters"
		}
		if strings.ContainsFunc(s, func(r rune) bool { return (f.Kind != "lines" || r != '\n' && r != '\t') && unwanted(r) }) {
			return "Has a character that cannot be used"
		}
	}
	return ""
}

func plain(n float64) string { return strings.TrimSuffix(fmt.Sprintf("%.2f", n), ".00") }

// Input checks a person's answers to the dialog of an action and returns what the extension gets: every
// field, as its kind. What is wrong is returned by field.
func (a Action) Input(in map[string]any) (map[string]any, map[string]string) {
	out, wrong := map[string]any{}, map[string]string{}
	for i := range a.Fields {
		f := &a.Fields[i]
		v, ok := in[f.ID]
		if s, is := v.(string); is && strings.TrimSpace(s) == "" {
			ok = false
		}
		if !ok || v == nil {
			switch {
			case f.Required:
				wrong[f.ID] = "Required"
			case f.Kind == "switch":
				out[f.ID] = false
			default:
				out[f.ID] = nil
			}
			continue
		}
		if says := f.answer(v); says != "" {
			wrong[f.ID] = says
			continue
		}
		out[f.ID] = v
	}
	for id := range in {
		if !slices.ContainsFunc(a.Fields, func(f Field) bool { return f.ID == id }) {
			wrong[id] = "There is no such question"
		}
	}
	return out, wrong
}

func value(at string, v *Value) error {
	if v.Kind != "" || v.Service != nil || v.Project != nil {
		return nil // checked where it was read
	}
	return said(at, v.Plain, 80, true)
}

// unwanted are letters that would let a page say something else than it seems to: control characters,
// and those that turn the direction of what follows.
func unwanted(r rune) bool {
	return unicode.IsControl(r) || r >= '\u202a' && r <= '\u202e' || r >= '\u2066' && r <= '\u2069' || r == '\u200e' || r == '\u200f' || r == '\u061c' || r == '\ufeff' || r == '\u2028' || r == '\u2029'
}

// shown is a letter that leaves something on the screen.
func shown(r rune) bool {
	return !unicode.IsSpace(r) && r != '\u2800' && !unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// Said checks words of an extension that stand outside a page, such as how a press ended: plain text on
// one line, or nothing.
func Said(at, s string) error { return said(at, s, maxText, false) }

func said(at, s string, most int, needed bool) error {
	switch {
	case needed && !strings.ContainsFunc(s, shown):
		return bad(at, "must say something")
	case utf8.RuneCountInString(s) > most:
		return bad(at, "at most %d letters", most)
	case strings.ContainsFunc(s, unwanted):
		return bad(at, "must be plain text on one line")
	}
	return nil
}

func first(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
