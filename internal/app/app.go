// Package app orders a server at a provider when a build waits, and deletes it before it costs another hour.
//
// It keeps only which server was chosen, and where each was ordered: Servera has the list of its build servers, the
// provider that of what was ordered, and each round (tend) compares the two and does what is left to do. So it can
// stop anywhere and begin again.
package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
	"github.com/servera-build/extension-temporary-build-servers/internal/page"
	"github.com/servera-build/extension-temporary-build-servers/internal/servera"
)

const (
	// An hour that has begun is charged in full. A server that has nothing to do goes this long before
	// its next one, and not sooner: the hour is paid for, and the next build finds a server with a cache.
	beforeTheHour = 3 * time.Minute
	// Servera gives up on a server that has not joined after ten minutes.
	joinsWithin = 11 * time.Minute
	// A server that takes no builds may do so again: after a restart of Servera all are away for a moment. This is
	// less than the five minutes in which Servera wants a server for a build.
	patience = 3 * time.Minute
	// A server Servera knows and its provider does not may just have been ordered.
	listed = time.Minute
	every  = 30 // seconds between two rounds
)

type App struct {
	api    *servera.Client
	clouds []cloud.Provider
	file   string // where the choice is kept
	now    func() time.Time
	woken  chan struct{}

	work     sync.Mutex // one round, press or farewell at a time; it guards what follows
	leaving  bool
	choice   *choice // nil until somebody chose
	owner    string  // this installation, as it is written on what is ordered
	projects int
	servers  []server
	builds   []build
	offers   []cloud.Offer        // the cheapest first
	offersAt map[string]time.Time // by provider
	places   places               // where the servers were ordered
	known    map[string]known     // by key, of the servers in the list
	said     error                // why a provider refused the last order, if it did
	unread   map[string]error     // by provider: why its list is not all there is
	blind    error                // why some servers at a provider may not be in the list
	problem  string               // why the last round did not do all there was to do
	sent     [32]byte             // the page Servera has
}

// server is a build server as Servera has it, with what its provider has.
type server struct {
	Key, Name, State, Arch string // State is starting, ready, away or retired
	Building, Places       int
	CreatedAt              time.Time
	JoinCommand            string
	at                     *cloud.Server // nil when no provider has one
	takes                  bool          // builds
	why                    error         // why it is still there
}

func (s server) idle() bool { return s.Building == 0 }

// room is how many more builds it takes.
func (s server) room() int {
	if !s.takes {
		return 0
	}
	return s.Places - s.Building
}

// build waits for a build server.
type build struct {
	ID, Service, Name, Arch string // Arch is "" when Servera does not know it
	CreatedAt               time.Time
}

func fits(a, b string) bool { return a == "" || b == "" || a == b }

func New(api *servera.Client, clouds []cloud.Provider, file string, now func() time.Time) *App {
	a := &App{api: api, clouds: clouds, file: file, now: now, woken: make(chan struct{}, 1), offersAt: map[string]time.Time{}}
	a.places = readPlaces(placesFile(file))
	if a.choice = readChoice(file); a.choice != nil && a.at(a.choice.Provider) == nil {
		a.choice = nil // its token was taken away
	}
	return a
}

// at is the provider with an ID, or nil.
func (a *App) at(id string) cloud.Provider {
	if i := slices.IndexFunc(a.clouds, func(c cloud.Provider) bool { return c.ID() == id }); i >= 0 {
		return a.clouds[i]
	}
	return nil
}

// Run works until ctx ends.
func (a *App) Run(ctx context.Context) error {
	var all sync.WaitGroup
	all.Go(func() {
		for ctx.Err() == nil {
			a.round(ctx)
			t := time.NewTimer(every * a.api.Pause)
			select {
			case <-a.woken:
			case <-t.C:
			case <-ctx.Done():
			}
			t.Stop()
		}
	})
	err := a.api.Run(ctx, servera.Extension{
		Changed: func(_ context.Context, topics []string) error {
			if len(topics) > 1 { // after a restart of Servera, which may be a backup with older pages
				a.work.Lock()
				a.sent = [32]byte{}
				a.work.Unlock()
			}
			select {
			case a.woken <- struct{}{}:
			default: // it is going to look anyway
			}
			return nil
		},
		Press: a.press,
		Leave: a.leave,
	})
	all.Wait()
	return err
}

func (a *App) round(ctx context.Context) {
	a.work.Lock()
	defer a.work.Unlock()
	if a.leaving {
		return
	}
	err := a.tend(ctx)
	if ctx.Err() != nil {
		return
	}
	was := a.problem
	if a.problem = ""; err != nil {
		a.problem = words(err)
	}
	if a.problem != was {
		slog.Info("the last round", "problem", a.problem)
	}
	if err := a.publish(ctx); err != nil && ctx.Err() == nil {
		slog.Error("cannot show how it is", "error", err)
	}
}

// look reads what there is. The servers come before the builds: a build that takes its place meanwhile is
// then in neither list, and nothing is ordered for it.
func (a *App) look(ctx context.Context) (left []cloud.Server, err error) {
	var about struct {
		ID       string
		Projects []struct{ ID string }
	}
	if err := a.api.Call(ctx, "GET", "/", nil, &about); err != nil {
		return nil, err
	}
	if about.ID == "" {
		return nil, errors.New("this Servera is too old for build servers: upgrade it")
	}
	a.owner, a.projects = about.ID, len(about.Projects)
	var servers []server
	if err := a.api.Call(ctx, "GET", "/build-servers", nil, &servers); err != nil {
		return nil, err
	}
	var builds []build
	if err := a.api.Call(ctx, "GET", "/builds", nil, &builds); err != nil {
		return nil, err
	}
	a.servers, a.builds, a.blind, a.unread = servers, builds, nil, map[string]error{}
	for i, s := range a.servers {
		a.servers[i].takes = s.State == "ready" || s.State == "starting" && a.now().Sub(s.CreatedAt) <= joinsWithin
	}
	var there []cloud.Server
	for _, c := range a.clouds {
		some, err := c.Servers(ctx, a.owner)
		if err != nil {
			a.unread[c.ID()] = err
		}
		if err != nil && !errors.As(err, new(cloud.LeftOut)) {
			a.blind = errors.Join(a.blind, err)
		}
		for i := range some {
			some[i].Provider = c.ID()
		}
		there = append(there, some...)
	}
	for _, h := range there {
		i := slices.IndexFunc(a.servers, func(s server) bool { return s.Key == h.Key })
		if i < 0 || a.servers[i].at != nil {
			left = append(left, h)
			continue
		}
		a.servers[i].at = &h
	}
	a.remember()
	return left, nil
}

func (a *App) tend(ctx context.Context) error {
	left, err := a.look(ctx)
	if err != nil {
		return err
	}
	var problems []error
	if a.blind != nil {
		problems = append(problems, a.blind)
	}
	for _, h := range left { // Servera does not know it any more: a backup of it was put back, or a call was lost
		problems = append(problems, a.at(h.Provider).Delete(ctx, h.ID))
	}
	now := a.now()
	var stay []server
	for _, s := range a.servers {
		age := now.Sub(s.CreatedAt)
		goes := false
		switch {
		case s.at == nil:
			s.why = a.missing(s)
			if goes = s.why == nil; !goes && (s.State != "starting" || age > listed) {
				problems = append(problems, s.why)
			}
		case s.State == "retired":
			goes = true
		case s.State == "starting":
			if goes = age > joinsWithin; goes {
				problems = append(problems, fmt.Errorf("%s did not connect to Servera", s.Name))
			}
		default:
			goes = s.idle() && (a.stale(s) || !a.wanted(s) && time.Hour-now.Sub(s.at.Created)%time.Hour <= beforeTheHour)
			if a.stale(s) && !goes {
				s.why = fmt.Errorf("%s lost its connection to Servera", s.Name)
				problems = append(problems, s.why)
			}
		}
		if s.at != nil && s.at.Why != nil {
			problems = append(problems, fmt.Errorf("%s: %w", s.Name, s.at.Why))
		}
		if goes {
			err := a.letGo(ctx, s)
			if err == nil {
				continue
			}
			if !errors.Is(err, errBuilds) {
				problems = append(problems, err)
				s.State, s.takes, s.why = "retired", false, err
				k := a.known[s.Key]
				k.failed++
				a.known[s.Key] = k
			}
		}
		stay = append(stay, s)
	}
	a.servers = stay
	return errors.Join(append(problems, a.order(ctx))...)
}

// wanted says whether a build waits that a server could take.
func (a *App) wanted(s server) bool {
	return slices.ContainsFunc(a.builds, func(b build) bool { return fits(s.Arch, b.Arch) })
}

var (
	errBuilds   = errors.New("it is building")
	errNoChoice = error(&cloud.Error{Says: "no server is chosen yet: choose one on its page"})
)

const elsewhere = "%s: not found with the token in its settings"

// letGo deletes a build server. Servera is told first, so that no build begins on it, and forgets it last: until
// then the next round finds it again.
func (a *App) letGo(ctx context.Context, s server) error {
	if s.at == nil {
		if why := a.missing(s); why != nil {
			return why // it would cost money for ever
		}
	}
	path := "/build-servers/" + s.Key
	switch err := a.api.Call(ctx, "POST", path+"/retire", nil, nil); servera.Code(err) {
	case "building":
		return errBuilds
	case "not-found":
	default:
		if err != nil {
			return err
		}
	}
	if s.at != nil {
		if err := a.at(s.at.Provider).Delete(ctx, s.at.ID); err != nil {
			return err
		}
	}
	if err := a.api.Call(ctx, "DELETE", path, nil, nil); err != nil {
		return err
	}
	slog.Info("a build server is gone", "name", s.Name)
	return nil
}

// ---- ordering ------------------------------------------------------------------------------------

// order gives each build that waits a place on a server, the oldest first, and orders servers for the rest.
func (a *App) order(ctx context.Context) error {
	free := make([]int, len(a.servers))
	for i, s := range a.servers {
		free[i] = s.room()
	}
	var problems []error
	no := map[string]error{} // why nothing more is ordered, by processor
	for _, b := range a.builds {
		place := slices.IndexFunc(a.servers, func(s server) bool { return fits(s.Arch, b.Arch) && !a.lost(s) })
		for i, s := range a.servers {
			if fits(s.Arch, b.Arch) && free[i] > 0 {
				place = i
				break
			}
		}
		if place >= 0 && free[place] > 0 {
			free[place]--
			continue
		}
		if no[b.Arch] == nil {
			s, err := a.orderOne(ctx, b.Arch)
			if err == nil {
				a.servers, free = append(a.servers, s), append(free, s.room()-1)
				continue
			}
			no[b.Arch] = err
			if c := servera.Code(err); err != errNoChoice && (c != "full" && c != "limit" || place < 0 && !passes(err)) { // else it waits for its turn
				problems = append(problems, a.reason(err))
			}
		}
		if place < 0 && !passes(no[b.Arch]) { // else one of those that build now has room for it later
			problems = append(problems, a.refuse(ctx, []build{b}, a.reason(no[b.Arch])))
		}
	}
	return errors.Join(problems...)
}

// reason is what is behind a limit of Servera's that stops an order, if that is known: a server that keeps its
// place although it takes no builds, or a provider that refused, which uses up one of the new servers an hour.
func (a *App) reason(err error) error {
	switch servera.Code(err) {
	case "full":
		if i := slices.IndexFunc(a.servers, func(s server) bool { return a.lost(s) && s.why != nil }); i >= 0 {
			return a.servers[i].why
		}
	case "limit":
		return cmp.Or(a.said, err)
	}
	return err
}

// passes says whether an error may be over while a build waits: no provider said that it is not.
func passes(err error) bool {
	if servera.Code(err) == "limit" {
		after := servera.After(err)
		return after > 0 && after <= patience
	}
	return cloud.Is(err, cloud.Busy) || !cloud.Answered(err) && servera.Code(err) == ""
}

// refuse tells Servera that nothing will be ordered for some builds.
func (a *App) refuse(ctx context.Context, builds []build, why error) error {
	var errs []error
	for _, b := range builds {
		err := a.api.Call(ctx, "PUT", "/builds/"+b.ID+"/refusal", map[string]string{"why": words(why)}, nil)
		if servera.Code(err) != "not-found" { // it waits no more
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// orderOne orders a server that builds for a processor. The order stands once Servera knows it: when an answer
// is lost, the next rounds see at the provider what became of it.
func (a *App) orderOne(ctx context.Context, arch string) (server, error) {
	if a.choice == nil {
		return server{}, errNoChoice
	}
	unread := a.readOffers(ctx, 0, a.choice.Provider)
	offers, err := a.choice.pick(a.offers, arch)
	if err != nil {
		return server{}, cmp.Or(unread, err)
	}
	key := strings.ToLower(rand.Text())
	var s server
	if err := a.api.Call(ctx, "PUT", "/build-servers/"+key, map[string]string{"arch": offers[0].Arch}, &s); err != nil {
		return server{}, err
	}
	for i, o := range offers {
		if i == 5 {
			break
		}
		a.places[key] = place{o.Provider, o.Location, a.at(o.Provider).Account()}
		if err = save(placesFile(a.file), a.places); err != nil {
			slog.Error("cannot keep where a server is ordered", "error", err)
			err = &cloud.Error{Says: "nothing is ordered, as it could not be written down"}
			break
		}
		err = a.at(o.Provider).Order(ctx, o, cloud.New{Owner: a.owner, Key: key, Name: s.Name, Script: script(s.JoinCommand)})
		if err == nil || !cloud.Answered(err) {
			slog.Info("ordered a build server", "name", s.Name, "type", o.Type, "location", o.Location, "error", err)
			s.at = &cloud.Server{Provider: o.Provider, Key: key, Created: a.now(), Type: o.Type, Location: o.Location}
			s.takes, a.said = true, nil
			return s, nil
		}
		if !cloud.Is(err, cloud.SoldOut) {
			break
		}
	}
	a.said = err
	delete(a.places, key) // the next round writes it down
	return server{}, errors.Join(err, a.api.Call(ctx, "DELETE", "/build-servers/"+key, nil, nil))
}

// readOffers reads what one provider has, or each of them for "", when that was last done longer ago than age.
func (a *App) readOffers(ctx context.Context, age time.Duration, only string) error {
	var problems []error
	for _, c := range a.clouds {
		if at, was := a.offersAt[c.ID()]; only != "" && only != c.ID() || was && a.now().Sub(at) < age {
			continue
		}
		offers, err := c.Offers(ctx)
		if err != nil {
			problems = append(problems, err)
		} else {
			a.offersAt[c.ID()] = a.now()
		}
		a.offers = slices.DeleteFunc(a.offers, func(o cloud.Offer) bool { return o.Provider == c.ID() })
		for _, o := range offers {
			o.Provider = c.ID()
			a.offers = append(a.offers, o)
		}
	}
	slices.SortStableFunc(a.offers, func(a, b cloud.Offer) int { return cmp.Compare(a.Hourly, b.Hourly) })
	return errors.Join(problems...)
}

// script is what a new server runs when it starts. Its provider gives this script, with the token in the command,
// to anything on the server that asks its metadata address, and a build runs other people's code: that address leads
// nowhere before anything else happens, and again after a restart, before Docker runs. cloud-init asks it first.
func script(join string) string {
	return `#!/bin/bash
set -e
export HOME=/root
cat > /etc/systemd/system/close-metadata.service <<'END'
[Unit]
Description=Keep builds away from the metadata address
After=network-online.target cloud-init.service
Before=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/ip route replace blackhole 169.254.169.254/32

[Install]
RequiredBy=docker.service
END
systemctl enable --now close-metadata.service
` + join + " --yes\n"
}

// words says an error to a person, in one line.
func words(err error) string {
	if many, ok := err.(interface{ Unwrap() []error }); ok {
		return words(many.Unwrap()[0]) // the others came from it
	}
	said := err.Error()
	switch servera.Code(err) {
	case "full":
		said = "it has as many build servers as it may have at a time: its settings say how many"
	case "limit":
		said = "it has added as many build servers as it may in an hour: its settings say how many"
	}
	return page.Plain(said, 150)
}

// ---- leaving -------------------------------------------------------------------------------------

// leave deletes everything at the providers. A build that runs ends first: it is called again until nothing is left.
func (a *App) leave(ctx context.Context) error {
	a.work.Lock()
	defer a.work.Unlock()
	a.leaving = true
	left, err := a.look(ctx)
	if err = cmp.Or(err, a.blind); err != nil {
		return err
	}
	var problems []error
	for _, h := range left {
		problems = append(problems, a.at(h.Provider).Delete(ctx, h.ID))
	}
	for _, s := range a.servers {
		if err := a.letGo(ctx, s); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", s.Name, err))
		}
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}
	for _, c := range a.clouds {
		problems = append(problems, c.Clean(ctx, a.owner))
	}
	return errors.Join(problems...)
}

// ---- pages ---------------------------------------------------------------------------------------

const deleteNow, chooseNow = "delete", "choose"

// press holds the work until Servera has the answer: a round would else send a page that the older one of the
// answer then replaces.
func (a *App) press(ctx context.Context, p servera.Press) servera.Result {
	a.work.Lock()
	r := a.pressed(ctx, p)
	r.Ended = func(error) {
		a.sent = [32]byte{} // it may have the page of the answer now
		a.work.Unlock()
	}
	return r
}

func (a *App) pressed(ctx context.Context, p servera.Press) servera.Result {
	if p.Action == chooseNow {
		return a.choose(ctx, p.Input)
	}
	if p.Action != deleteNow {
		return servera.Failed("This version has no such button")
	}
	if _, err := a.look(ctx); err != nil {
		return servera.Failed(page.Plain(capital(words(err)), 160))
	}
	i := slices.IndexFunc(a.servers, func(s server) bool { return s.Key == p.Row })
	said := "It was gone already"
	if i >= 0 {
		if a.servers[i].at != nil {
			said = "It is deleted"
		}
		switch err := a.letGo(ctx, a.servers[i]); {
		case errors.Is(err, errBuilds):
			return servera.Failed("It is building: try again when it is done")
		case err != nil:
			return servera.Failed(page.Plain(capital(words(err)), 160))
		}
		a.servers = slices.Delete(a.servers, i, i+1)
	}
	return servera.Result{Result: "done", Say: said, Pages: map[string]*page.Page{"home": a.home()}}
}

func (a *App) publish(ctx context.Context) error {
	if err := a.readOffers(ctx, 10*time.Minute, ""); err != nil {
		slog.Info("no prices to show", "error", err)
	}
	home := a.home()
	raw, err := json.Marshal(home)
	if err != nil {
		return err
	}
	is := sha256.Sum256(raw)
	if a.sent == is {
		return nil
	}
	if err := a.api.Call(ctx, "PUT", "/pages/home", home, nil); err != nil {
		return err
	}
	a.sent = is
	return nil
}
