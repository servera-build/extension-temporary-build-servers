// Package hetzner is the part of Hetzner's Cloud API that build servers need.
package hetzner

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
)

const API = "https://api.hetzner.cloud/v1"

type Client struct {
	URL   string
	Token string
	HTTP  *http.Client
}

func New(token string) *Client {
	return &Client{URL: API, Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

func (*Client) ID() string   { return "hetzner" }
func (*Client) Name() string { return "Hetzner" }
func (c *Client) Account() string {
	is := sha256.Sum256([]byte(c.Token))
	return hex.EncodeToString(is[:8])
}

// refusal says a no of Hetzner to a person. Of an error on their side nobody knows what was done.
func refusal(code int, kind, message string) error {
	if message = cmp.Or(message, http.StatusText(code)); code >= 500 {
		return fmt.Errorf("Hetzner: %s", message)
	}
	e := &cloud.Error{Says: "Hetzner: " + message}
	switch kind {
	case "unauthorized":
		e.Says = "Hetzner does not accept the token: put a new one into its settings"
	case "forbidden", "token_readonly":
		e.Says = "the Hetzner token may only read: make one that may read and write"
	case "resource_limit_exceeded":
		e.Says = "the Hetzner project has reached its limit of servers"
	case "resource_unavailable", "placement_error":
		e.Kind = cloud.SoldOut
	case "rate_limit_exceeded", "conflict", "maintenance":
		e.Kind = cloud.Busy
	}
	return e
}

var errGone = &cloud.Error{Says: "Hetzner has no such thing"}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err // the address says nothing to a person
		}
		return fmt.Errorf("Hetzner does not answer: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("Hetzner does not answer: %w", err)
	}
	if resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusNotFound {
			return errGone
		}
		var says struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(raw, &says)
		return refusal(resp.StatusCode, says.Error.Code, says.Error.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// all reads every page of a list.
func all[T any](ctx context.Context, c *Client, list string, query url.Values) ([]T, error) {
	var out []T
	if query == nil {
		query = url.Values{}
	}
	query.Set("per_page", "50")
	for page := 1; ; {
		query.Set("page", strconv.Itoa(page))
		var raw map[string]json.RawMessage
		if err := c.do(ctx, http.MethodGet, "/"+list+"?"+query.Encode(), nil, &raw); err != nil {
			return nil, err
		}
		var some []T
		if err := json.Unmarshal(raw[list], &some); err != nil {
			return nil, err
		}
		out = append(out, some...)
		var meta struct {
			Pagination struct {
				Next *int `json:"next_page"`
			}
		}
		if raw["meta"] != nil {
			if err := json.Unmarshal(raw["meta"], &meta); err != nil {
				return nil, err
			}
		}
		if meta.Pagination.Next == nil {
			return out, nil
		}
		page = *meta.Pagination.Next
	}
}

// ---- what can be ordered -------------------------------------------------------------------------

func (c *Client) Offers(ctx context.Context) ([]cloud.Offer, error) {
	places, err := all[struct{ Name, City, Country string }](ctx, c, "locations", nil)
	if err != nil {
		return nil, err
	}
	var money struct{ Pricing struct{ Currency string } }
	if err := c.do(ctx, http.MethodGet, "/pricing", nil, &money); err != nil {
		return nil, err
	}
	place := map[string]string{}
	for _, p := range places {
		place[p.Name] = p.City + ", " + p.Country
	}
	type kind struct {
		Name, Architecture string
		Cores, Disk        int
		Memory             float64
		Prices             []struct {
			Location string
			Hourly   struct{ Net string } `json:"price_hourly"`
		}
		Locations []struct {
			Name        string
			Available   bool
			Deprecation *struct{}
		}
	}
	kinds, err := all[kind](ctx, c, "server_types", nil)
	if err != nil {
		return nil, err
	}
	var out []cloud.Offer
	for _, k := range kinds {
		arch := map[string]string{"x86": "amd64", "arm": "arm64"}[k.Architecture]
		for _, l := range k.Locations {
			if arch == "" || !l.Available || l.Deprecation != nil {
				continue
			}
			for _, p := range k.Prices {
				if price, err := strconv.ParseFloat(p.Hourly.Net, 64); p.Location == l.Name && err == nil {
					out = append(out, cloud.Offer{Type: k.Name, Location: l.Name, Place: place[l.Name], Arch: arch,
						Cores: k.Cores, Memory: k.Memory, Disk: k.Disk, Hourly: price, Currency: money.Pricing.Currency})
				}
			}
		}
	}
	return out, nil
}

// ---- servers -------------------------------------------------------------------------------------

// The labels of a server say which installation it was ordered for, and which build server of Servera it is.
// Nothing without both is ever deleted.
const (
	labelOwner = "servera-extension"
	labelKey   = "servera-build-server"
)

// Servers are those that were ordered for owner.
func (c *Client) Servers(ctx context.Context, owner string) ([]cloud.Server, error) {
	type server struct {
		ID         int64
		Created    time.Time
		Labels     map[string]string
		Type       struct{ Name string } `json:"server_type"`
		Location   struct{ Name string }
		Datacenter struct{ Location struct{ Name string } }
	}
	list, err := all[server](ctx, c, "servers", url.Values{"label_selector": {labelOwner + "=" + owner + "," + labelKey}})
	if err != nil {
		return nil, err
	}
	var out []cloud.Server
	for _, s := range list {
		// Looked at again here: what is deleted must not hang on the filter alone.
		if s.Labels[labelOwner] == owner && s.Labels[labelKey] != "" {
			out = append(out, cloud.Server{ID: strconv.FormatInt(s.ID, 10), Key: s.Labels[labelKey], Created: s.Created,
				Type: s.Type.Name, Location: cmp.Or(s.Location.Name, s.Datacenter.Location.Name)})
		}
	}
	return out, nil
}

func (c *Client) Order(ctx context.Context, o cloud.Offer, n cloud.New) error {
	key, err := c.lockedKey(ctx, n.Owner)
	if err != nil {
		if !cloud.Answered(err) { // nobody knows about the key, but no server was ordered
			err = &cloud.Error{Kind: cloud.Busy, Says: err.Error()}
		}
		return err
	}
	return c.do(ctx, http.MethodPost, "/servers", map[string]any{
		"name": n.Name, "server_type": o.Type, "location": o.Location, "image": "ubuntu-24.04", "ssh_keys": []int64{key},
		"user_data": n.Script, "labels": map[string]string{labelOwner: n.Owner, labelKey: n.Key},
	}, nil)
}

func (c *Client) Delete(ctx context.Context, id string) error {
	return gone(c.do(ctx, http.MethodDelete, "/servers/"+url.PathEscape(id), nil, nil))
}

func gone(err error) error {
	if errors.Is(err, errGone) {
		return nil
	}
	return err
}

type sshKey struct {
	ID     int64
	Labels map[string]string
}

func (c *Client) sshKeys(ctx context.Context, owner string) ([]sshKey, error) {
	list, err := all[sshKey](ctx, c, "ssh_keys", url.Values{"label_selector": {labelOwner + "=" + owner}})
	return slices.DeleteFunc(list, func(k sshKey) bool { return k.Labels[labelOwner] != owner }), err
}

// lockedKey is an SSH key nobody can sign in with: its private half is thrown away here. A server ordered
// without a key gets a root password instead, which the internet could try.
func (c *Client) lockedKey(ctx context.Context, owner string) (int64, error) {
	have, err := c.sshKeys(ctx, owner)
	if err != nil || len(have) > 0 {
		return append(have, sshKey{})[0].ID, err
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		return 0, err
	}
	const kind = "ssh-ed25519"
	wire := slices.Concat([]byte{0, 0, 0, byte(len(kind))}, []byte(kind), []byte{0, 0, 0, byte(len(pub))}, pub)
	var made struct {
		Key sshKey `json:"ssh_key"`
	}
	err = c.do(ctx, http.MethodPost, "/ssh_keys", map[string]any{"name": "servera-build-servers-" + owner,
		"public_key": kind + " " + base64.StdEncoding.EncodeToString(wire), "labels": map[string]string{labelOwner: owner}}, &made)
	return made.Key.ID, err
}

// Clean deletes that key.
func (c *Client) Clean(ctx context.Context, owner string) error {
	have, err := c.sshKeys(ctx, owner)
	for _, k := range have {
		err = errors.Join(err, gone(c.do(ctx, http.MethodDelete, fmt.Sprint("/ssh_keys/", k.ID), nil, nil)))
	}
	return err
}
