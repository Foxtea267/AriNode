package panel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Foxtea267/AriNode/conf"
)

func TestSourceOptionalTransitions(t *testing.T) {
	var phase atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := phase.Load()
		if r.URL.Path == "/api/v2/server/alivelist" {
			if p == 9 {
				fmt.Fprint(w, "{}")
				return
			}
			if p == 10 {
				fmt.Fprint(w, `{"alive":{}}`)
				return
			}
			fmt.Fprint(w, `{"alive":{"1":1}}`)
			return
		}
		switch p {
		case 0:
			fmt.Fprint(w, `{"alive":{"1":1},"ips":{"1":["[::ffff:192.0.2.1]:123"]}}`)
		case 1:
			w.WriteHeader(404)
		case 2:
			w.WriteHeader(405)
		case 3:
			w.WriteHeader(403)
		case 4:
			w.WriteHeader(500)
		case 5:
			fmt.Fprint(w, "{")
		case 6:
			fmt.Fprint(w, "{}")
		case 7:
			fmt.Fprint(w, `{"alive":{},"ips":{}}`)
		case 8:
			time.Sleep(400 * time.Millisecond)
		}
	}))
	defer s.Close()
	c, _ := New(&conf.ApiConfig{APIHost: s.URL, Key: "test", MachineID: 5, NodeID: 1, NodeType: "vless"})
	c.client.SetTimeout(150 * time.Millisecond).SetRetryCount(0)
	for i, want := range []string{"identities", "count-only/missing", "count-only/missing", "count-only/forbidden", "count-only/unavailable", "count-only/invalid", "count-only/invalid", "count-only/incomplete", "count-only/unavailable"} {
		phase.Store(int32(i))
		counts, err := c.GetUserAlive()
		if err != nil || c.AliveStatus != want || counts[1] != 1 {
			t.Fatalf("phase=%d status=%s err=%v", i, c.AliveStatus, err)
		}
		if i == 0 && c.AliveIPs[1][0] != "192.0.2.1" {
			t.Fatal("mapped source")
		}
		if i > 0 && c.AliveIPs != nil {
			t.Fatal("stale IPs retained")
		}
	}
	phase.Store(9)
	previous := c.AliveAt
	if _, err := c.GetUserAlive(); err == nil || previous != c.AliveAt {
		t.Fatal("invalid snapshot renewed")
	}
	phase.Store(10)
	if a, err := c.GetUserAlive(); err != nil || len(a) != 0 || c.AliveStatus != "empty" {
		t.Fatal("explicit empty failed")
	}
	phase.Store(0)
	if _, err := c.GetUserAlive(); err != nil || c.AliveStatus != "identities" {
		t.Fatal("plugin recovery failed")
	}
}

func TestSourceNullLimitAndVersionFallback(t *testing.T) {
	for _, machine := range []int{0, 39} {
		var native, versioned atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/user"):
				fmt.Fprint(w, `{"users":[{"id":1,"uuid":"user","device_limit":null}]}`)
			case strings.HasSuffix(r.URL.Path, "/alivelist"):
				fmt.Fprint(w, `{"source_version":1,"ips":{},"alive":{}}`)
			case strings.HasSuffix(r.URL.Path, "/alive-v1"):
				versioned.Add(1)
				w.WriteHeader(404)
			default:
				native.Add(1)
			}
		}))
		c, _ := New(&conf.ApiConfig{APIHost: s.URL, NodeID: 1, NodeType: "vless", MachineID: machine, Key: "test"})
		users, err := c.GetUserList()
		if err != nil || len(users) != 1 || users[0].DeviceLimit != 0 {
			t.Fatal("null limit")
		}
		if _, err = c.GetUserAlive(); err != nil {
			t.Fatal(err)
		}
		if c.ReportSources(map[int][]string{1: {}}, map[int]string{1: "epoch"}) == nil || native.Load() != 0 || versioned.Load() == 0 {
			t.Fatal("versioned report downgraded after error")
		}
		s.Close()
	}
}
