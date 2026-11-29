package node

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/conf"
	"github.com/Foxtea267/AriNode/limiter"
)

func TestOfflineDeviceClearRetriedAfterHTTP200Rejection(t *testing.T) {
	for _, machine := range []int{0, 39} {
		t.Run(fmt.Sprint(machine), func(t *testing.T) {
			var reports []map[int][]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data map[int][]string
				if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
					t.Error(err)
				}
				reports = append(reports, data)
				if len(reports) == 2 {
					// The PHP app answered HTTP 200 but did not apply the clear.
					fmt.Fprint(w, `{"data":false,"message":"not accepted"}`)
				} else {
					fmt.Fprint(w, `{"data":true}`)
				}
			}))
			defer server.Close()
			api, err := panel.New(&conf.ApiConfig{APIHost: server.URL, Key: "test", NodeType: "vless", NodeID: 7, MachineID: machine})
			if err != nil {
				t.Fatal(err)
			}
			limiter.Init()
			tag := t.Name()
			l := limiter.AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{{Id: 1, Uuid: "user"}}, nil)
			defer limiter.DeleteLimiter(tag)
			c := NewController(&fakeCore{}, api, &conf.Options{})
			c.limiter = l
			l.CheckLimit(tag+"|user", "192.0.2.1", true, true)
			release := l.TrackDeviceIP(tag+"|user", "192.0.2.1")
			defer release()
			if err := c.reportOnlineDevices(nil); err != nil {
				t.Fatal(err)
			}
			release()
			if err := c.reportOnlineDevices(nil); err == nil {
				t.Fatal("HTTP 200 panel rejection was accepted as an offline clear")
			}
			if !c.reportedOnline[1] {
				t.Fatal("failed clear was forgotten")
			}
			if err := c.reportOnlineDevices(nil); err != nil {
				t.Fatal(err)
			}
			if len(reports) != 3 || len(reports[0][1]) != 1 {
				t.Fatalf("unexpected device reports: %v", reports)
			}
			for _, report := range reports[1:] {
				if ips, exists := report[1]; !exists || ips == nil || len(ips) != 0 {
					t.Fatalf("retry did not explicitly clear the user: %v", report)
				}
			}
			if err := c.reportOnlineDevices(nil); err != nil || len(reports) != 3 {
				t.Fatal("acknowledged clear was repeated")
			}
		})
	}
}
