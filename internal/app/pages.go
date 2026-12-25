package app

import (
	"strconv"
	"strings"

	"github.com/servera-build/extension-temporary-build-servers/internal/page"
)

const maxRows = 99 // of a block with room for 100

func (a *App) home() *page.Page {
	p := &page.Page{Blocks: []page.Block{}, Actions: map[string]page.Action{}}
	building, starting := 0, 0
	for _, s := range a.servers {
		if s.Building > 0 {
			building += s.Building
		} else if s.State == "starting" {
			starting++
		}
	}
	switch {
	case a.problem != "":
		p.State = &page.State{Is: "broken", Text: "Not everything works", Note: page.Cut(a.problem, 80)}
		if len([]rune(a.problem)) > 80 {
			p.Blocks = append(p.Blocks, page.Block{ID: "problem", Kind: "log", Title: "Problem", Lines: []string{a.problem}})
		}
	case len(a.clouds) == 0:
		p.State = &page.State{Is: "waiting", Text: "No provider yet", Note: "add one in its settings"}
	case a.projects == 0:
		p.State = &page.State{Is: "off", Text: "No projects chosen", Note: "choose some in its settings"}
	case a.choice == nil && len(a.servers) == 0:
		p.State = &page.State{Is: "waiting", Text: "Choose a server", Note: "nothing is ordered before that"}
	case building > 0:
		p.State = &page.State{Is: "working", Text: "Building " + plural(building, "deployment", "deployments")}
	case starting > 0:
		p.State = &page.State{Is: "working", Text: plural(starting, "server is", "servers are") + " starting"}
	case len(a.servers) > 0:
		p.State = &page.State{Is: "fine", Text: "Ready for the next build", Note: "a server without a build goes before its next paid hour"}
	default:
		p.State = &page.State{Is: "fine", Text: "No server now", Note: "one is ordered when a build waits"}
	}

	servers := page.Block{ID: "servers", Kind: "rows", Title: "Servers", Empty: "None, so nothing is paid for"}
	for _, s := range a.servers {
		row := page.Row{ID: s.Key, Title: s.Name}
		if s.at != nil {
			row.Note = a.at(s.at.Provider).Name() + " " + s.at.Type + " in " + s.at.Location
		}
		switch {
		case s.Building > 0:
			row.State, row.Value = "working", "Building "+strconv.Itoa(s.Building)
		case s.State == "starting":
			row.State, row.Value = "working", "Starting"
		case s.State == "ready":
			row.State, row.Value = "fine", "Ready"
		case s.State == "retired":
			row.State, row.Value = "waiting", "Being deleted"
		default:
			row.State, row.Value = "broken", "Not connected"
		}
		if s.Building == 0 {
			row.Menu = []string{deleteNow}
			p.Actions[deleteNow] = page.Action{Label: "Delete", Danger: true, Confirm: "It is deleted at its provider. The hour that has begun is paid for all the same."}
		}
		servers.Rows = append(servers.Rows, row)
	}
	p.Blocks = append(p.Blocks, servers)

	if len(a.builds) > 0 {
		waits := page.Block{ID: "builds", Kind: "rows", Title: "Builds That Wait"}
		for i, b := range a.builds {
			if i == maxRows {
				waits.Rows = append(waits.Rows, page.Row{ID: "more", Title: strconv.Itoa(len(a.builds)-i) + " more"})
				break
			}
			waits.Rows = append(waits.Rows, page.Row{ID: b.ID, Title: page.Service(b.Service), Value: page.Moment(b.CreatedAt), Opens: page.Opens("deployment", b.ID)})
		}
		p.Blocks = append(p.Blocks, waits)
	}

	if a.choice != nil && len(a.offers) > 0 {
		row := page.Row{ID: "next", Title: a.choice.String()}
		if o, err := a.choice.pick(a.offers, ""); err != nil {
			row.State, row.Note = "broken", "None is free now"
		} else {
			row.Title = a.at(o[0].Provider).Name() + " " + o[0].Type + " in " + o[0].Location
			row.Note = size(o[0]) + ", " + o[0].Place
			row.Value = price(o[0]) + " an hour without VAT"
		}
		p.Blocks = append(p.Blocks, page.Block{ID: "next", Kind: "rows", Title: "The Next Server", Rows: []page.Row{row}})
	}
	if d := a.dialog(); len(a.offers) > 0 && len(d.Fields[1].Options) > 0 {
		p.Main, p.Actions[chooseNow] = chooseNow, d
	}
	return p
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
