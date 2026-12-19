package node

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/conf"
	"github.com/Foxtea267/AriNode/limiter"
)

func TestSourceGenerationThresholdAndAck(t *testing.T) {
	type snapshot struct {
		Alive  map[int][]string
		Epochs map[int]string
	}
	var snapshots []snapshot
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/server/alivelist":
			if r.Header.Get("X-AriNode-Sources") != "1" {
				t.Error("no negotiation")
			}
			fmt.Fprint(w, `{"alive":{},"ips":{},"source_version":1}`)
		case "/api/v2/server/alive-v1":
			var data snapshot
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
			}
			snapshots = append(snapshots, data)
			if len(snapshots) == 1 {
				w.WriteHeader(503)
				return
			}
			fmt.Fprint(w, `{"data":true}`)
		default:
			t.Error("unexpected fallback")
		}
	}))
	defer s.Close()
	api, _ := panel.New(&conf.ApiConfig{APIHost: s.URL, Key: "test", NodeType: "vless", NodeID: 2, MachineID: 3})
	if _, err := api.GetUserAlive(); err != nil {
		t.Fatal(err)
	}
	limiter.Init()
	old := []panel.UserInfo{{Id: 1, Uuid: "old", DeviceLimit: 1}}
	next := []panel.UserInfo{{Id: 1, Uuid: "new", DeviceLimit: 1}}
	l := limiter.AddLimiter("n", &conf.LimitConfig{}, old, nil)
	defer limiter.DeleteLimiter("n")
	c := NewController(&fakeCore{}, api, &conf.Options{DeviceOnlineMinTraffic: 5})
	c.limiter = l
	_, release := l.AcquireSource("n|old", "192.0.2.1")
	if err := c.reportOnlineDevices(nil); err != nil || len(snapshots) != 0 {
		t.Fatal("missing traffic counted as above threshold")
	}
	if _, other := l.AcquireSource("n|old", "192.0.2.2"); other != nil {
		t.Fatal("threshold bypassed quota")
	}
	if err := c.reportOnlineDevices(nil); err == nil || len(snapshots) != 1 {
		t.Fatal("persistent low-traffic source disappeared")
	}
	l.UpdateUser("n", next, old)
	_, newRelease := l.AcquireSource("n|new", "192.0.2.2")
	release()
	if err := c.reportOnlineDevices([]panel.UserTraffic{{UID: 1, Upload: 5000}}); err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 2 || len(snapshots[1].Alive[1]) != 1 || snapshots[1].Alive[1][0] != "192.0.2.2" || len(snapshots[0].Epochs[1]) != 64 || snapshots[0].Epochs[1] == snapshots[1].Epochs[1] {
		t.Fatal("rotation mixed generation")
	}
	newRelease()
	if err := c.reportOnlineDevices(nil); err != nil || len(snapshots) != 3 || snapshots[2].Alive[1] == nil || len(snapshots[2].Alive[1]) != 0 || snapshots[1].Epochs[1] != snapshots[2].Epochs[1] {
		t.Fatal("missing epoch-bound clear")
	}
}

func TestSourceClusterRetryAfterRotation(t *testing.T) {
	var got []panel.ClusterReport
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v panel.ClusterReport
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		got = append(got, v)
		if len(got) == 1 {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"accepted": true, "report_id": v.ReportID})
	}))
	defer s.Close()
	api, _ := panel.New(&conf.ApiConfig{APIHost: s.URL, Key: "test", NodeType: "vless", NodeID: 2, Cluster: &conf.ClusterConfig{Domain: "pool.example.com", MemberID: "one"}})
	limiter.Init()
	old := []panel.UserInfo{{Id: 1, Uuid: "old"}}
	next := []panel.UserInfo{{Id: 1, Uuid: "new"}}
	l := limiter.AddLimiter("cluster", &conf.LimitConfig{}, old, nil)
	defer limiter.DeleteLimiter("cluster")
	c := NewController(&clusterCore{}, api, &conf.Options{})
	c.tag, c.limiter, c.info = "cluster", l, &panel.NodeInfo{PushInterval: time.Minute}
	_, release := l.AcquireSource("cluster|old", "192.0.2.1")
	c.reportUserTrafficTask()
	l.UpdateUser("cluster", next, old)
	release()
	c.reportUserTrafficTask()
	c.reportUserTrafficTask()
	if len(got) != 3 || len(got[0].Alive) != 1 || len(got[1].Alive) != 0 || len(got[2].Alive) != 0 || got[0].ReportID != got[1].ReportID || got[1].Traffic[1] != [2]int64{10, 20} {
		t.Fatal("stale cluster identity or changed billing retry")
	}
}
