package extui

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/extension-temporary-build-servers/internal/extui/words"
)

// View is a page as the dashboard and the apps draw it: names filled in, numbers written out, and with
// every button what it does and asks. Nothing in it has to be worked out again by an app, which reads
// kinds and tones as open words: one it does not know is drawn as nothing special.
type View struct {
	Page   string      `json:"page"`
	Title  string      `json:"title" description:"The extension's name on its first page."`
	Under  string      `json:"under,omitempty" description:"The page that Back leads to. Empty on the first page."`
	State  *ViewState  `json:"state,omitempty"`
	Main   *Button     `json:"main,omitempty" description:"The one main button."`
	Second *Button     `json:"second,omitempty" description:"A quieter button beside it, when there is only one other thing to do."`
	Menu   []Button    `json:"menu,omitempty" description:"Everything else, behind a menu; what destroys comes last."`
	Blocks []ViewBlock `json:"blocks" nullable:"false"`
}

type ViewState struct {
	Tone string `json:"tone" enum:"success,warning,danger,neutral"`
	Busy bool   `json:"busy" description:"Its dot moves."`
	Text string `json:"text,omitempty"`
	Note string `json:"note,omitempty"`
}

type ViewBlock struct {
	ID    string `json:"id"`
	Kind  string `json:"kind" description:"rows, figures, chart or log. An app draws a kind it does not know as nothing; it is never sent one above the level it asked for."`
	Title string `json:"title,omitempty"`

	Rows  []ViewRow `json:"rows,omitempty"`
	Add   *Button   `json:"add,omitempty" description:"The last row of the block: it adds one."`
	Empty string    `json:"empty,omitempty" description:"Said when there are no rows. Without it there is only the button that adds one."`

	Items []ViewFigure `json:"items,omitempty"`

	Unit   string     `json:"unit,omitempty" enum:"count,bytes,percent,seconds,"`
	From   *time.Time `json:"from,omitempty"`
	Step   int        `json:"step,omitempty" description:"Seconds between two values."`
	Series []Series   `json:"series,omitempty"`

	Lines []string `json:"lines,omitempty"`
}

type ViewRow struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	State *ViewState `json:"state,omitempty"`
	Note  string     `json:"note,omitempty"`
	Value *ViewValue `json:"value,omitempty"`
	Open  *ViewPlace `json:"open,omitempty" description:"Where the whole row leads."`
	Press *Button    `json:"press,omitempty" description:"Its own button, at its end."`
	Menu  []Button   `json:"menu,omitempty"`
}

type ViewFigure struct {
	Label string    `json:"label"`
	Value ViewValue `json:"value"`
}

// ViewValue is ready to be shown, except a moment, which is said in the reader's own time.
type ViewValue struct {
	Text string     `json:"text"`
	At   *time.Time `json:"at,omitempty" description:"A moment: said as how long ago it was. text is then for programs."`
}

// ViewPlace has one of: a page of the extension, a place in Servera, or an address outside.
type ViewPlace struct {
	Page          string     `json:"page,omitempty"`
	ProjectID     *uuid.UUID `json:"projectId,omitempty"`
	EnvironmentID *uuid.UUID `json:"environmentId,omitempty"`
	ServiceID     *uuid.UUID `json:"serviceId,omitempty"`
	DeploymentID  *uuid.UUID `json:"deploymentId,omitempty"`
	URL           string     `json:"url,omitempty" description:"Outside Servera: opened in the browser, and marked as such."`
}

// Button is something a person can press. A press sends action, block, row and seen
// back as they are here.
type Button struct {
	Action  string  `json:"action"`
	Block   string  `json:"block,omitempty"`
	Row     string  `json:"row,omitempty"`
	Label   string  `json:"label" description:"With … when a dialog opens first."`
	Danger  bool    `json:"danger,omitempty"`
	Seen    string  `json:"seen" description:"Stands for what this button says and asks. A press is refused when it is no longer that."`
	Confirm string  `json:"confirm,omitempty" description:"Asked before it is done."`
	Submit  string  `json:"submit,omitempty" description:"The button of its dialog."`
	Fields  []Field `json:"fields,omitempty"`
}

// Dialog says whether pressing it opens one first.
func (b Button) Dialog() bool { return b.Confirm != "" || len(b.Fields) > 0 }

// Names fills in what a page only points to. What is not there, or not the extension's to see, is ok ==
// false: the page then says so and leads nowhere.
type Names interface {
	Service(id uuid.UUID) (name string, at ViewPlace, ok bool)
	Project(id uuid.UUID) (name string, at ViewPlace, ok bool)
	Deployment(id uuid.UUID) (at ViewPlace, ok bool)
}

// Tone is the colour of a state's dot, and whether it moves (docs/design/experience.md).
func Tone(state string) (tone string, busy bool) {
	switch state {
	case "fine":
		return "success", false
	case "working":
		return "warning", true
	case "waiting":
		return "warning", false
	case "broken":
		return "danger", false
	}
	return "neutral", false
}

// Compile makes the view of a page for an app that draws up to level.
func Compile(id, extension string, p *Page, names Names, level int) *View {
	v := &View{Page: id, Title: p.Title, Under: p.Under, Blocks: []ViewBlock{}}
	if id == "home" {
		v.Title = extension
	} else if v.Under == "" {
		v.Under = "home"
	}
	if s := p.State; s != nil {
		tone, busy := Tone(s.Is)
		v.State = &ViewState{Tone: tone, Busy: busy, Text: s.Text, Note: s.Note}
	}
	c := compiler{p, names}
	v.Main = c.button(p.Main, "", "")
	v.Menu = c.menu(p.Menu, "", "")
	if len(v.Menu) == 1 && !v.Menu[0].Danger {
		v.Second, v.Menu = &v.Menu[0], nil
	}
	for i := range p.Blocks {
		b := c.block(&p.Blocks[i])
		// A title tells blocks apart: a page with one block, whose name is the page's, needs none.
		if len(p.Blocks) == 1 && strings.EqualFold(b.Title, v.Title) {
			b.Title = ""
		}
		v.Blocks = append(v.Blocks, lower(b, level)...)
	}
	return v
}

type compiler struct {
	page  *Page
	names Names
}

const gone = "Not there any more"

func (c compiler) block(b *Block) ViewBlock {
	out := ViewBlock{ID: b.ID, Kind: b.Kind, Title: b.Title, Empty: b.Empty, Unit: b.Unit, From: b.From, Step: b.Step, Series: b.Series, Lines: b.Lines}
	out.Add = c.button(b.Add, b.ID, "")
	if b.Kind == "rows" && len(b.Rows) == 0 && out.Empty == "" && out.Add == nil { // what can be done there says enough
		out.Empty = "Nothing here"
	}
	for i := range b.Rows {
		r := &b.Rows[i]
		title, _ := c.text(r.Title)
		row := ViewRow{ID: r.ID, Title: title, Note: r.Note, Press: c.button(r.Press, b.ID, r.ID), Menu: c.menu(r.Menu, b.ID, r.ID)}
		if r.State != "" {
			tone, busy := Tone(r.State)
			row.State = &ViewState{Tone: tone, Busy: busy}
		}
		if r.Value != nil {
			value := c.value(*r.Value)
			row.Value = &value
		}
		if r.Opens != nil {
			row.Open = c.place(*r.Opens)
		}
		out.Rows = append(out.Rows, row)
	}
	for _, f := range b.Items {
		out.Items = append(out.Items, ViewFigure{Label: f.Label, Value: c.value(f.Value)})
	}
	return out
}

func (c compiler) text(t Text) (string, bool) {
	name, ok := t.Plain, true
	switch {
	case t.Service != nil:
		name, _, ok = c.names.Service(*t.Service)
	case t.Project != nil:
		name, _, ok = c.names.Project(*t.Project)
	}
	if !ok {
		return gone, false
	}
	return name, true
}

func (c compiler) place(p Place) *ViewPlace {
	var at ViewPlace
	ok := true
	switch {
	case p.Page != "":
		at.Page = p.Page
	case p.Link != "":
		at.URL = p.Link
	case p.Service != nil:
		_, at, ok = c.names.Service(*p.Service)
	case p.Project != nil:
		_, at, ok = c.names.Project(*p.Project)
	case p.Deployment != nil:
		at, ok = c.names.Deployment(*p.Deployment)
	}
	if !ok {
		return nil
	}
	return &at
}

func (c compiler) value(v Value) ViewValue {
	switch v.Kind {
	case "":
		text, _ := c.text(v.Text)
		return ViewValue{Text: text}
	case "time":
		at := v.Time.UTC()
		return ViewValue{Text: at.Format(time.RFC3339), At: &at}
	}
	return ViewValue{Text: number(v)}
}

func number(v Value) string {
	switch v.Kind {
	case "count":
		return words.Count(int(v.Number))
	case "bytes":
		return words.Bytes(v.Number)
	case "seconds":
		if v.Number < 1 {
			return words.Latency(v.Number * 1000)
		}
		return words.Duration(time.Duration(math.Min(v.Number, 1e9) * float64(time.Second)))
	case "uptime":
		// Rounded down, and never up to 100: a page that says so after an outage would be lying.
		return strings.TrimSuffix(fmt.Sprintf("%.2f", math.Floor(v.Number*100+1e-9)/100), ".00") + "%"
	case "money":
		return money(v.Number, v.Unit)
	}
	return words.Percent(v.Number)
}

func money(n float64, unit string) string {
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	cents := int64(math.Round(n * 100))
	text := words.Count(int(cents / 100))
	if cents%100 != 0 {
		text += fmt.Sprintf(".%02d", cents%100)
	}
	if mark, ok := map[string]string{"EUR": "€", "USD": "$", "GBP": "£", "TRY": "₺"}[unit]; ok {
		return sign + mark + text
	}
	return sign + text + " " + unit
}

func (c compiler) menu(names []string, block, row string) []Button {
	var calm, danger []Button
	for _, name := range names {
		b := c.button(name, block, row)
		if b.Danger {
			danger = append(danger, *b)
		} else {
			calm = append(calm, *b)
		}
	}
	return append(calm, danger...)
}

func (c compiler) button(name, block, row string) *Button {
	if name == "" {
		return nil
	}
	a := c.page.Actions[name]
	b := &Button{Action: name, Block: block, Row: row, Label: a.Label, Danger: a.Danger, Confirm: a.Confirm, Submit: a.Submit, Fields: a.Fields, Seen: Seen(c.page, name, block, row)}
	if b.Dialog() {
		b.Label += "…"
		if b.Submit == "" {
			b.Submit = a.Label
		}
	}
	return b
}

// Seen stands for what a person saw when they pressed: the button, what it asks, and the row it is on
// with what the row says. It is "" where the page has no such button there.
func Seen(p *Page, action, block, row string) string {
	a, ok := p.Actions[action]
	if !ok {
		return ""
	}
	var on any
	switch {
	case block == "":
		if p.Main != action && !contains(p.Menu, action) {
			return ""
		}
		on = p.Title
	default:
		b := find(p.Blocks, func(b *Block) bool { return b.ID == block })
		if b == nil {
			return ""
		}
		if row == "" {
			if b.Add != action {
				return ""
			}
			on = b.Title
			break
		}
		r := find(b.Rows, func(r *Row) bool { return r.ID == row })
		if r == nil || r.Press != action && !contains(r.Menu, action) {
			return ""
		}
		// Not its state, note or value: they move by themselves, and a press should not fail for that.
		on = r.Title
	}
	// Nor what a field starts with: the person sees that and answers it.
	a.Fields = append([]Field{}, a.Fields...)
	for i := range a.Fields {
		a.Fields[i].Value = nil
	}
	said, _ := json.Marshal([]any{action, a, block, row, on})
	h := sha256.Sum256(said)
	return base64.RawURLEncoding.EncodeToString(h[:9])
}

func contains(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

func find[T any](list []T, is func(*T) bool) *T {
	for i := range list {
		if is(&list[i]) {
			return &list[i]
		}
	}
	return nil
}

// Outline is what has to be on the screen for a view, as text: the same for every app, whose tests
// write it from what they are about to draw. How that looks is for people to check.
func Outline(v *View) string {
	var b strings.Builder
	line := func(indent string, parts ...string) {
		var said []string
		for _, p := range parts {
			if p != "" {
				said = append(said, p)
			}
		}
		b.WriteString(indent + strings.Join(said, " | ") + "\n")
	}
	line("", "# "+v.Title, prefixed("< ", v.Under))
	if v.State != nil {
		line("", dot(v.State), v.State.Text, v.State.Note)
	}
	if v.Main != nil || v.Second != nil || len(v.Menu) > 0 {
		line("", outButton("[[", v.Main, "]]"), outButton("[", v.Second, "]"), outMenu(v.Menu))
	}
	for _, k := range v.Blocks {
		line("", "## "+k.Kind, k.Title)
		switch k.Kind {
		case "rows":
			for _, r := range k.Rows {
				value := ""
				if r.Value != nil {
					value = "= " + r.Value.Text
				}
				line("  ", dot(r.State), r.Title, prefixed("~ ", r.Note), value, outPlace(r.Open), outButton("[", r.Press, "]"), outMenu(r.Menu))
			}
			if len(k.Rows) == 0 && k.Empty != "" {
				line("  ", "~ "+k.Empty)
			}
			if k.Add != nil {
				line("  ", outButton("+ ", k.Add, ""))
			}
		case "figures":
			for _, f := range k.Items {
				line("  ", f.Label, "= "+f.Value.Text)
			}
		case "chart":
			for _, s := range k.Series {
				gaps := 0
				for _, v := range s.Values {
					if v == nil {
						gaps++
					}
				}
				line("  ", s.Name, words.Plural(len(s.Values), "value", "values"), words.Plural(gaps, "gap", "gaps"))
			}
		case "log":
			for _, l := range k.Lines {
				line("  ", "> "+l)
			}
		}
	}
	return b.String()
}

func prefixed(with, s string) string {
	if s == "" {
		return ""
	}
	return with + s
}

func dot(s *ViewState) string {
	switch {
	case s == nil:
		return ""
	case s.Busy:
		return "(" + s.Tone + ", busy)"
	}
	return "(" + s.Tone + ")"
}

func outButton(before string, b *Button, after string) string {
	if b == nil {
		return ""
	}
	said := before + b.Label + after
	if b.Danger {
		said += "!"
	}
	return said
}

func outMenu(menu []Button) string {
	var labels []string
	for _, b := range menu {
		labels = append(labels, outButton("", &b, ""))
	}
	return prefixed("... ", strings.Join(labels, ", "))
}

func outPlace(p *ViewPlace) string {
	switch {
	case p == nil:
		return ""
	case p.Page != "":
		return "-> page " + p.Page
	case p.URL != "":
		return "-> link " + p.URL
	case p.DeploymentID != nil:
		return "-> deployment"
	case p.ServiceID != nil:
		return "-> service"
	}
	return "-> project"
}
