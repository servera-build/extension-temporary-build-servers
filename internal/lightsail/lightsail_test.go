package lightsail

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
)

type obj = map[string]any

// The example of AWS's own documentation.
func TestSign(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	sign(req, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "iam", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	if got := req.Header.Get("Authorization"); got != "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, "+
		"SignedHeaders=content-type;host;x-amz-date, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7" {
		t.Error(got)
	}
}

func TestLightsail(t *testing.T) {
	var mu sync.Mutex
	made := map[string][]obj{} // by region
	no := map[string]string{}  // by region
	soldOut := false
	var opened []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		at, action := r.URL.Path[1:], strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "Lightsail_20161128.")
		var in obj
		_ = json.NewDecoder(r.Body).Decode(&in)
		says := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		if code := no[at]; code != "" {
			status := 400
			if code == "ServiceException" {
				status = 500
			}
			says(status, obj{"__type": "com.amazonaws.lightsail#" + code, "message": "no"})
			return
		}
		switch action {
		case "GetRegions":
			region := func(name, city string) obj {
				if name != at { // AWS tells the zones of the region that is asked, and of no other
					return obj{"name": name, "displayName": city, "availabilityZones": []obj{}}
				}
				return obj{"name": name, "displayName": city, "availabilityZones": []obj{{"zoneName": name + "a", "state": "unavailable"}, {"zoneName": name + "b", "state": "available"}}}
			}
			says(200, obj{"regions": []obj{region("us-east-1", "Virginia"), region("ap-south-1", "Mumbai")}})
		case "GetBundles":
			end := map[string]string{"us-east-1": "_0", "ap-south-1": "_1"}[at]
			bundle := func(id string, addresses int, platform string) obj {
				return obj{"bundleId": id + end, "price": 44.0, "ramSizeInGb": 8.0, "cpuCount": 2, "diskSizeInGb": 160, "isActive": true, "publicIpv4AddressCount": addresses, "supportedPlatforms": []string{platform}}
			}
			if in["pageToken"] == nil {
				says(200, obj{"bundles": []obj{bundle("large_win_3", 1, "WINDOWS"), bundle("large_ipv6_3", 0, "LINUX_UNIX")}, "nextPageToken": "2"})
				return
			}
			says(200, obj{"bundles": []obj{bundle("large_3", 1, "LINUX_UNIX")}})
		case "GetInstances":
			says(200, obj{"instances": append([]obj{{"name": "theirs", "tags": []obj{{"key": "servera-extension", "value": "me"}}}}, made[at]...)})
		case "CreateInstances":
			in["name"], in["createdAt"] = in["instanceNames"].([]any)[0], 1.7e9
			made[at] = append(made[at], in)
			if soldOut {
				made[at] = nil
				says(200, obj{"operations": []obj{{"status": "Failed", "errorCode": "InsufficientInstanceCapacity"}}})
				return
			}
			in["state"] = obj{"name": "pending"}
			in["networking"] = obj{"ports": []obj{{"fromPort": 22, "toPort": 22, "protocol": "tcp"}}}
			says(200, obj{"operations": []obj{{"status": "Started"}}})
		case "OpenInstancePublicPorts":
			opened = append(opened, fmt.Sprint(at, in))
			made[at][0]["networking"] = obj{"ports": []any{in["portInfo"]}}
			says(200, obj{})
		case "DeleteInstance":
			if len(made[at]) == 0 {
				says(404, obj{"__type": "NotFoundException"})
				return
			}
			made[at] = nil
			says(200, obj{})
		default:
			t.Errorf("no such action: %s", action)
		}
	}))
	defer s.Close()
	c, ctx := New("id", "secret"), t.Context()
	c.URL = func(region string) string { return s.URL + "/" + region }

	offers, err := c.Offers(ctx)
	if err != nil || len(offers) != 2 {
		t.Fatalf("%v %+v", err, offers)
	}
	if o := offers[1]; o != (cloud.Offer{Ref: "ap-south-1b/large_3_1", Type: "large_3", Location: "ap-south-1", Place: "Mumbai", Arch: "amd64", Cores: 2, Memory: 8, Disk: 160, Hourly: 0.0591, Currency: "USD"}) {
		t.Errorf("%+v", o)
	}
	if err := c.Order(ctx, offers[1], cloud.New{Owner: "me", Key: "k", Name: "build-k", Script: "run"}); err != nil {
		t.Fatal(err)
	}
	if m := made["ap-south-1"][0]; m["availabilityZone"] != "ap-south-1b" || m["bundleId"] != "large_3_1" || m["userData"] != "run" {
		t.Errorf("%v", m)
	}
	mine, err := c.Servers(ctx, "me")
	if err != nil || len(mine) != 1 || mine[0].ID != "ap-south-1/build-k" || mine[0].Key != "k" || mine[0].Created.Unix() != 1.7e9 {
		t.Errorf("%v %+v", err, mine)
	}
	if theirs, _ := c.Servers(ctx, "other"); len(theirs) != 0 {
		t.Errorf("%+v", theirs)
	}

	// A computer without a public address opens the connection to it, and Lightsail has a firewall of its own.
	if len(opened) != 0 {
		t.Errorf("one that does not run yet refuses: %v", opened)
	}
	made["ap-south-1"][0]["state"] = obj{"name": "running"}
	for range 2 {
		if mine, err := c.Servers(ctx, "me"); err != nil || mine[0].Why != nil {
			t.Errorf("%v %+v", err, mine)
		}
	}
	if len(opened) != 1 || opened[0] != "ap-south-1map[instanceName:build-k portInfo:map[fromPort:51820 protocol:udp toPort:51820]]" {
		t.Errorf("once: %v", opened)
	}
	soldOut = true
	if err := c.Order(ctx, offers[0], cloud.New{Owner: "me", Key: "k2", Name: "build-k2"}); !cloud.Is(err, cloud.SoldOut) {
		t.Errorf("sold out: %v", err)
	}
	for _, err := range []error{refusal(500, "InsufficientInstanceCapacity", ""), refusal(400, "ServiceException", "(InsufficientInstanceCapacity) no")} {
		if !cloud.Is(err, cloud.SoldOut) {
			t.Errorf("sold out: %v", err)
		}
	}

	no["us-east-1"] = "AccessDeniedException"
	if mine, err := c.Servers(ctx, "me"); !errors.As(err, new(cloud.LeftOut)) || err.Error() != "us-east-1: Lightsail: no" || len(mine) != 1 {
		t.Errorf("a region it may not use is left out, and said: %v %v", mine, err)
	}
	no["us-east-1"] = "ServiceException"
	if mine, err := c.Servers(ctx, "me"); err == nil || cloud.Answered(err) || len(mine) != 1 {
		t.Errorf("a region that fails is an error, and the others are there: %v %v", mine, err)
	}
	no["us-east-1"], no["ap-south-1"] = "UnrecognizedClientException", "UnrecognizedClientException"
	if _, err := c.Servers(ctx, "me"); !cloud.Is(err, cloud.Refused) || !strings.Contains(err.Error(), "access key") {
		t.Errorf("%v", err)
	}
	clear(no)
	for range 2 { // one that is gone is deleted
		if err := c.Delete(ctx, mine[0].ID); err != nil || len(made["ap-south-1"]) != 0 {
			t.Error(err)
		}
	}
}

// AWS closes a connection that nobody used for a while, at the moment it is used again. A question is asked once
// more; an order is not.
func TestClosedConnection(t *testing.T) {
	var mu sync.Mutex
	used := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if used[r.RemoteAddr]++; used[r.RemoteAddr] > 1 {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer s.Close()
	c := New("id", "secret")
	c.URL = func(string) string { return s.URL }
	ask := func(action string) error { return c.do(t.Context(), "us-east-1", action, map[string]any{}, nil) }
	if err := cmp.Or(ask("GetRegions"), ask("GetRegions")); err != nil {
		t.Error(err)
	}
	if ask("CreateInstances") == nil {
		t.Error("a server may be ordered twice")
	}
}
