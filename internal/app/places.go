package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
)

// place is where a server was ordered. It is written before the order: a server without one was never ordered.
type place struct {
	Provider string `json:"provider"`
	Location string `json:"location"`
	Account  string `json:"account"` // of cloud.Provider: another one may not see the server
}

// places are by key, in a file beside the choice.
type places map[string]place

func placesFile(choice string) string { return filepath.Join(filepath.Dir(choice), "servers.json") }

func readPlaces(file string) places {
	out := places{}
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Error("cannot read where the servers were ordered", "error", err)
	}
	return out
}

// known is what is remembered of a server from one round to the next.
type known struct {
	useless time.Time // since when it takes no builds, or zero
	failed  int       // how often it could not be deleted
}

// remember notes where the servers are and which of them take no builds.
func (a *App) remember() {
	was, had := a.known, a.places
	a.known, a.places = map[string]known{}, places{}
	for _, s := range a.servers {
		k := was[s.Key]
		if s.takes {
			k.useless = time.Time{}
		} else if k.useless.IsZero() {
			k.useless = a.now()
		}
		a.known[s.Key] = k
		if p, ok := had[s.Key]; s.at != nil {
			a.places[s.Key] = place{s.at.Provider, s.at.Location, a.at(s.at.Provider).Account()}
		} else if ok {
			a.places[s.Key] = p
		}
	}
	if !maps.Equal(had, a.places) {
		if err := save(placesFile(a.file), a.places); err != nil {
			slog.Error("cannot keep where the servers were ordered", "error", err)
		}
	}
}

// stale says whether a server has taken no builds for so long that it is not going to.
func (a *App) stale(s server) bool {
	return !s.takes && a.now().Sub(a.known[s.Key].useless) >= patience
}

// lost says whether no build should wait for the place of a server. After one failed delete the next may work.
func (a *App) lost(s server) bool { return a.stale(s) && a.known[s.Key].failed != 1 }

// missing says why a server that no provider lists may be there all the same, and cost money. It is nil for one
// that was never ordered, or is gone.
func (a *App) missing(s server) error {
	p, ordered := a.places[s.Key]
	joined := s.State != "starting" && s.State != "retired"
	c := a.at(p.Provider)
	switch {
	case !joined && a.now().Sub(s.CreatedAt) <= listed:
		return fmt.Errorf("%s was just ordered, and is not listed yet", s.Name)
	case !ordered && a.blind != nil:
		return a.blind
	case !ordered && !joined:
		return nil
	case !ordered:
		return fmt.Errorf(elsewhere, s.Name)
	case c == nil:
		return fmt.Errorf("%s is at a provider whose key is no longer in the settings", s.Name)
	case c.Account() != p.Account:
		return fmt.Errorf(elsewhere, s.Name)
	}
	err := a.unread[p.Provider]
	if out := cloud.LeftOut(nil); errors.As(err, &out) {
		if err = out[p.Location]; err != nil {
			err = fmt.Errorf("%s is in %s: %w", s.Name, p.Location, err)
		}
	}
	if err == nil && joined && (!s.idle() || !a.stale(s)) { // it was at work a moment ago
		err = fmt.Errorf(elsewhere, s.Name)
	}
	return err
}
