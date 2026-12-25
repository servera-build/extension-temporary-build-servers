// Package cloud is what build servers need of whoever rents servers. A new provider is one package with a
// Provider in it, a line in main.go, and its token in extension.compose.yaml.
package cloud

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

type Provider interface {
	ID() string   // stays the same for ever: it is kept with what was chosen
	Name() string // for a person
	// Account is something about the key that is no secret and changes with it: what one key sees, another may not.
	Account() string
	// Offers are what can be ordered now. What it returns with an error is true, but not all there is.
	Offers(ctx context.Context) ([]Offer, error)
	// Servers are those that were ordered for owner, and never any other: what Servera does not know is deleted.
	// What it returns with an error is true, but not all there is. The error is a LeftOut when all but some
	// locations that refuse are in it.
	Servers(ctx context.Context, owner string) ([]Server, error)
	Order(ctx context.Context, o Offer, n New) error
	// Delete deletes a server; one that is gone is deleted.
	Delete(ctx context.Context, id string) error
	// Clean deletes what else there is of owner, once its servers are gone.
	Clean(ctx context.Context, owner string) error
}

// Offer is a type of server at a location that has one free now.
type Offer struct {
	Provider       string // its ID; the app fills it in
	Ref            string // what else the provider needs to order it
	Type, Location string
	Place          string // the location for a person, such as "Helsinki, FI"
	Arch           string // amd64 or arm64
	Cores          int
	Memory         float64 // GB
	Disk           int     // GB
	Hourly         float64 // without VAT
	Currency       string  // such as EUR
}

type Server struct {
	Provider string // as in Offer
	ID       string
	Key      string // of the build server
	Created  time.Time
	Type     string
	Location string
	Why      error // what does not work with it, if anything
}

// New is a server to order: an Ubuntu that runs Script as root when it starts.
type New struct{ Owner, Key, Name, Script string }

// Error is a provider that answered no, so that nothing was done. After any other error nobody knows.
type Error struct {
	Kind Kind
	Says string // to a person, in one line
}

type Kind int

const (
	Refused Kind = iota // it will not change by itself
	SoldOut             // another type or location may be free
	Busy                // later it may work
)

func (e *Error) Error() string { return e.Says }

// LeftOut are the locations that refuse, each with why. An account has some that it never used, so this matters
// only for a server that may be in one of them.
type LeftOut map[string]error

func (l LeftOut) Error() string {
	at := slices.Min(slices.Collect(maps.Keys(l)))
	return at + ": " + l[at].Error()
}

// Is says whether err is a no of this kind.
func Is(err error, k Kind) bool {
	e := (*Error)(nil)
	return errors.As(err, &e) && e.Kind == k
}

// Answered says whether err is a no of any kind.
func Answered(err error) bool { return errors.As(err, new(*Error)) }
