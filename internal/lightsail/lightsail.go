// Package lightsail is the part of Amazon Lightsail's API that build servers need. Every region is asked for itself.
package lightsail

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
)

type Client struct {
	KeyID, Secret string
	HTTP          *http.Client
	URL           func(region string) string
	regions       []region // as they were when they were last read
	leftOut       string   // the regions that refused the last time, and why, as it is in the log
}

func New(keyID, secret string) *Client {
	return &Client{KeyID: strings.TrimSpace(keyID), Secret: strings.TrimSpace(secret), HTTP: &http.Client{Timeout: 30 * time.Second},
		URL: func(region string) string { return "https://lightsail." + region + ".amazonaws.com/" }}
}

func (*Client) ID() string   { return "lightsail" }
func (*Client) Name() string { return "Lightsail" }

func (c *Client) Account() string { return c.KeyID }

var errGone = &cloud.Error{Says: "Lightsail has no such thing"}

// refusal says a no of AWS to a person. Of an error on their side nobody knows what was done.
func refusal(status int, kind, message string) error {
	kind = kind[strings.LastIndex(kind, "#")+1:]
	message = cmp.Or(message, kind, http.StatusText(status))
	// The status it comes with is not in AWS's guide.
	if full := "InsufficientInstanceCapacity"; strings.Contains(kind, full) || strings.Contains(message, full) {
		return &cloud.Error{Kind: cloud.SoldOut, Says: "Lightsail has none free there now"}
	}
	if status >= 500 {
		return fmt.Errorf("Lightsail: %s", message)
	}
	e := &cloud.Error{Says: "Lightsail: " + message}
	switch kind {
	case "NotFoundException":
		return errGone
	case "UnrecognizedClientException", "InvalidClientTokenId", "InvalidSignatureException", "IncompleteSignatureException", "UnauthenticatedException":
		e.Says = "AWS does not accept the access key: put a new one into its settings"
	case "ThrottlingException", "TooManyRequestsException", "AccountSetupInProgressException", "RegionSetupInProgressException":
		e.Kind = cloud.Busy
	}
	return e
}

func (c *Client) do(ctx context.Context, region, action string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL(region), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "Lightsail_20161128."+action)
	sign(req, body, c.KeyID, c.Secret, region, "lightsail", time.Now())
	if strings.HasPrefix(action, "Get") {
		req.Header["Idempotency-Key"] = []string{} // is not sent: it has Go ask again when AWS just closed the connection
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err // the address says nothing to a person
		}
		return fmt.Errorf("Lightsail does not answer in %s: %w", region, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("Lightsail does not answer in %s: %w", region, err)
	}
	if resp.StatusCode >= 300 {
		var says struct {
			Type    string `json:"__type"`
			Message string // or "message"
		}
		_ = json.Unmarshal(raw, &says)
		return refusal(resp.StatusCode, says.Type, says.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// all reads every page of a list in one region.
func all[T any](ctx context.Context, c *Client, region, action, list string) ([]T, error) {
	var out []T
	in := map[string]any{}
	if action == "GetRegions" {
		in["includeAvailabilityZones"] = true
	}
	for {
		var raw map[string]json.RawMessage
		if err := c.do(ctx, region, action, in, &raw); err != nil {
			return nil, err
		}
		var some []T
		if raw[list] != nil {
			if err := json.Unmarshal(raw[list], &some); err != nil {
				return nil, err
			}
		}
		out = append(out, some...)
		var next string
		if raw["nextPageToken"] != nil {
			if err := json.Unmarshal(raw["nextPageToken"], &next); err != nil {
				return nil, err
			}
		}
		if next == "" {
			return out, nil
		}
		in["pageToken"] = next
	}
}

type region struct {
	Name, DisplayName string
	AvailabilityZones []struct{ ZoneName, State string }
}

func (c *Client) readRegions(ctx context.Context) error {
	regions, err := all[region](ctx, c, "us-east-1", "GetRegions", "regions")
	if err == nil {
		c.regions = regions
	}
	return err
}

// everywhere asks all regions at once. What it returns is there even when some region did not answer. One that
// refuses while another answers is most likely one this account does not use, or may not: it is in out.
func everywhere[T any](ctx context.Context, c *Client, action, list string) (got map[string][]T, out cloud.LeftOut, err error) {
	if c.regions == nil {
		if err := c.readRegions(ctx); err != nil {
			return nil, nil, err
		}
	}
	var mu sync.Mutex
	var wait sync.WaitGroup
	got, out = map[string][]T{}, cloud.LeftOut{}
	var unknown []error
	for _, r := range c.regions {
		wait.Go(func() {
			some, err := all[T](ctx, c, r.Name, action, list)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				got[r.Name] = some
			case cloud.Is(err, cloud.Refused):
				out[r.Name] = err
			default:
				unknown = append(unknown, err)
			}
		})
	}
	wait.Wait()
	if now := fmt.Sprint(map[string]error(out)); now != c.leftOut {
		slog.Info("regions that are left out", "why", now)
		c.leftOut = now
	}
	if len(got) == 0 {
		unknown = slices.AppendSeq(unknown, maps.Values(out))
	}
	return got, out, errors.Join(unknown...)
}

// ---- what can be ordered -------------------------------------------------------------------------

// The month AWS turns its monthly prices into hourly ones with.
const hoursOfMonth = 744

func (c *Client) Offers(ctx context.Context) ([]cloud.Offer, error) {
	if err := c.readRegions(ctx); err != nil {
		return nil, err
	}
	type bundle struct {
		BundleID               string
		Price, RAMSizeInGb     float64
		CPUCount, DiskSizeInGb int
		PublicIpv4AddressCount int
		IsActive               bool
		SupportedPlatforms     []string
	}
	bundles, _, err := everywhere[bundle](ctx, c, "GetBundles", "bundles")
	// Only the region itself tells its zones: of the others there are none in the list.
	own, _, zoneErr := everywhere[region](ctx, c, "GetRegions", "regions")
	var out []cloud.Offer
	for _, r := range c.regions {
		zone := ""
		for _, same := range own[r.Name] {
			for _, z := range same.AvailabilityZones {
				if zone == "" && same.Name == r.Name && z.State == "available" {
					zone = z.ZoneName
				}
			}
		}
		for _, b := range bundles[r.Name] {
			// Without an IPv4 address much of what a build downloads is out of reach.
			if zone == "" || !b.IsActive || b.PublicIpv4AddressCount == 0 || !slices.Contains(b.SupportedPlatforms, "LINUX_UNIX") {
				continue
			}
			// The same plan is medium_3_0 in one region and medium_3_1 in another.
			name := b.BundleID
			if i := strings.LastIndex(name, "_"); i > 0 {
				name = name[:i]
			}
			out = append(out, cloud.Offer{Ref: zone + "/" + b.BundleID, Type: name, Location: r.Name, Place: r.DisplayName, Arch: "amd64",
				Cores: b.CPUCount, Memory: b.RAMSizeInGb, Disk: b.DiskSizeInGb, Hourly: math.Round(b.Price/hoursOfMonth*1e4) / 1e4, Currency: "USD"})
		}
	}
	return out, errors.Join(err, zoneErr)
}

// ---- servers -------------------------------------------------------------------------------------

// The tags of a server say which installation it was ordered for, and which build server of Servera it is.
// Nothing without both is ever deleted.
const (
	tagOwner = "servera-extension"
	tagKey   = "servera-build-server"
)

type tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type port struct {
	From     int    `json:"fromPort"`
	To       int    `json:"toPort"`
	Protocol string `json:"protocol"`
}

// mesh is where Servera's servers reach each other. Lightsail has a firewall of its own that keeps it closed, and a
// server without a public address has to open the connection to the build server.
var mesh = port{51820, 51820, "udp"}

func (p port) isMesh() bool {
	return p.From <= mesh.From && p.To >= mesh.To && (p.Protocol == mesh.Protocol || p.Protocol == "all")
}

// Servers also opens the port of the mesh on those that run: a server that was just ordered refuses that.
func (c *Client) Servers(ctx context.Context, owner string) ([]cloud.Server, error) {
	type instance struct {
		Name, BundleID string
		CreatedAt      float64 // seconds
		Tags           []tag
		State          struct{ Name string }
		Networking     struct{ Ports []port }
	}
	there, refused, err := everywhere[instance](ctx, c, "GetInstances", "instances")
	var out []cloud.Server
	for at, instances := range there {
		for _, i := range instances {
			of := map[string]string{}
			for _, t := range i.Tags {
				of[t.Key] = t.Value
			}
			if of[tagOwner] == owner && of[tagKey] != "" {
				s := cloud.Server{ID: at + "/" + i.Name, Key: of[tagKey], Created: time.UnixMilli(int64(i.CreatedAt * 1000)), Type: i.BundleID, Location: at}
				if i.State.Name == "running" && !slices.ContainsFunc(i.Networking.Ports, port.isMesh) {
					s.Why = c.do(ctx, at, "OpenInstancePublicPorts", map[string]any{"instanceName": i.Name, "portInfo": mesh}, nil)
				}
				out = append(out, s)
			}
		}
	}
	if err == nil && len(refused) > 0 {
		err = refused
	}
	return out, err
}

func (c *Client) Order(ctx context.Context, o cloud.Offer, n cloud.New) error {
	zone, bundle, _ := strings.Cut(o.Ref, "/")
	var says struct {
		Operations []struct{ Status, ErrorCode, ErrorDetails string }
	}
	err := c.do(ctx, o.Location, "CreateInstances", map[string]any{
		"instanceNames": []string{n.Name}, "availabilityZone": zone, "bundleId": bundle, "blueprintId": "ubuntu_24_04",
		"userData": n.Script, "tags": []tag{{tagOwner, n.Owner}, {tagKey, n.Key}},
	}, &says)
	for _, op := range says.Operations {
		if op.Status == "Failed" {
			return refusal(http.StatusBadRequest, op.ErrorCode, op.ErrorDetails)
		}
	}
	return err
}

func (c *Client) Delete(ctx context.Context, id string) error {
	at, name, _ := strings.Cut(id, "/")
	err := c.do(ctx, at, "DeleteInstance", map[string]any{"instanceName": name, "forceDeleteAddOns": true}, nil)
	if errors.Is(err, errGone) {
		return nil
	}
	return err
}

// Clean has nothing to do: a server is all that is ordered. Its key pair is the account's own.
func (c *Client) Clean(context.Context, string) error { return nil }
