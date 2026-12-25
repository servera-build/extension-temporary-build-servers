package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
	"github.com/servera-build/extension-temporary-build-servers/internal/page"
	"github.com/servera-build/extension-temporary-build-servers/internal/servera"
)

// choice is the server to order. Nothing is ordered before somebody made it.
type choice struct {
	Provider string `json:"provider"`
	Type     string `json:"type"`
	Location string `json:"location"` // "" is the cheapest that has one free
}

func readChoice(file string) *choice {
	raw, err := os.ReadFile(file)
	c := &choice{}
	if err == nil {
		err = json.Unmarshal(raw, c)
	}
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Error("cannot read which server was chosen", "error", err)
		}
		return nil
	}
	return c
}

// save writes a file beside the old one first, so that a power cut leaves one of the two.
func save(file string, v any) error {
	raw, err := json.Marshal(v)
	if err == nil {
		err = os.WriteFile(file+".new", raw, 0o600)
	}
	if err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

func (c *choice) String() string {
	if c.Location == "" {
		return c.Type
	}
	return c.Type + " in " + c.Location
}

// pick are the offers it stands for, in their order: the cheapest first.
func (c *choice) pick(offers []cloud.Offer, arch string) ([]cloud.Offer, error) {
	var out []cloud.Offer
	for _, o := range offers {
		if o.Provider != c.Provider || o.Type != c.Type {
			continue
		}
		if !fits(o.Arch, arch) {
			return nil, &cloud.Error{Says: fmt.Sprintf("%s is %s, and this needs %s: choose another server on its page", c.Type, o.Arch, arch)}
		}
		if c.Location == "" || o.Location == c.Location {
			out = append(out, o)
		}
	}
	if len(out) == 0 {
		return nil, &cloud.Error{Says: fmt.Sprintf("no %s is free now: choose another server on its page, or try again later", c)}
	}
	return out, nil
}

// suits says whether builds have room on it: they run out of less.
func suits(o cloud.Offer) bool { return o.Memory >= 4 }

// dialog asks for a choice, from what the providers have free now. It starts with what is chosen, or else with
// the cheapest that builds fast.
func (a *App) dialog() page.Action {
	now := a.choice
	if now == nil {
		if i := slices.IndexFunc(a.offers, func(o cloud.Offer) bool { return o.Arch == "amd64" && o.Cores >= 4 && o.Memory >= 8 }); i >= 0 {
			now = &choice{a.offers[i].Provider, a.offers[i].Type, a.offers[i].Location}
		}
	}
	location := page.Field{ID: "location", Kind: "choice", Label: "Location", Required: true}
	kind := page.Field{ID: "type", Kind: "choice", Label: "Server Type, with the price of an hour", Required: true}
	add := func(f *page.Field, value, label string, is bool) {
		// Servera takes 50; the cheapest come first.
		if len(f.Options) == 50 || slices.ContainsFunc(f.Options, func(o page.Option) bool { return o.Value == value }) {
			return
		}
		f.Options = append(f.Options, page.Option{Value: value, Label: page.Cut(label, 80)})
		if is {
			f.Value = value
		}
	}
	for _, c := range a.clouds {
		add(&location, c.ID()+":", c.Name()+": wherever it costs least", now != nil && *now == choice{c.ID(), now.Type, ""})
	}
	for _, o := range a.offers {
		if !suits(o) {
			continue
		}
		name := ""
		if len(a.clouds) > 1 {
			name = a.at(o.Provider).Name() + " "
		}
		add(&location, o.Provider+":"+o.Location, name+o.Location+", "+o.Place, now != nil && now.Provider == o.Provider && now.Location == o.Location)
		add(&kind, o.Provider+":"+o.Type, fmt.Sprintf("%s%s, %s, from %s", name, o.Type, size(o), price(o)), now != nil && now.Provider == o.Provider && now.Type == o.Type)
	}
	label := "Choose Server"
	if a.choice != nil {
		label = "Change Server"
	}
	return page.Action{Label: label, Submit: "Save", Fields: []page.Field{location, kind}}
}

func (a *App) choose(ctx context.Context, in map[string]any) servera.Result {
	said := func(field string) (provider, what string) {
		s, _ := in[field].(string)
		provider, what, _ = strings.Cut(s, ":")
		return
	}
	at, location := said("location")
	provider, kind := said("type")
	no := func(field, why string) servera.Result {
		return servera.Result{Result: "failed", Errors: map[string]string{field: page.Plain(why, 160)}}
	}
	if at != provider {
		return no("type", "Choose a type and a location of the same provider")
	}
	unread := a.readOffers(ctx, 0, provider)
	c := &choice{provider, kind, location}
	if _, err := c.pick(a.offers, ""); err != nil {
		if unread != nil {
			return servera.Failed(page.Plain(capital(words(unread)), 160))
		}
		var where []string
		for _, o := range a.offers {
			if o.Provider == provider && o.Type == kind {
				where = append(where, o.Location)
			}
		}
		if len(where) == 0 {
			return no("type", "None is free now")
		}
		return no("type", "Free only in "+strings.Join(where, ", "))
	}
	if err := save(a.file, c); err != nil {
		slog.Error("cannot keep which server was chosen", "error", err)
		return servera.Failed("It could not be saved")
	}
	a.choice, a.said = c, nil
	return servera.Result{Result: "done", Say: "The next server is " + c.String(), Pages: map[string]*page.Page{"home": a.home()}}
}

func size(o cloud.Offer) string {
	return fmt.Sprintf("%s, %d cores, %g GB", o.Arch, o.Cores, o.Memory)
}

func price(o cloud.Offer) string {
	return strings.TrimSpace(o.Currency + " " + strconv.FormatFloat(o.Hourly, 'f', -1, 64))
}
