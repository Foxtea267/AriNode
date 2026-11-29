package panel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Foxtea267/AriNode/conf"
)

func TestOnlineReportRequiresActualAcknowledgement(t *testing.T) {
	for _, machine := range []int{0, 39} {
		for _, tc := range []struct {
			body string
			ok   bool
		}{
			{`{"data":true}`, true},
			{`{"data":true,"code":0,"message":"success"}`, true},
			{`true`, true},
			{`{"data":false}`, false},
			{`{"data":null}`, false},
			{`{"data":true,"code":400}`, false},
			{`{"data":true,"error":"denied"}`, false},
			{`{"message":"not accepted"}`, false},
			{`{}`, false},
			{`<html>panel login</html>`, false},
			{``, false},
		} {
			t.Run(fmt.Sprintf("machine=%d/%s", machine, tc.body), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = fmt.Fprint(w, tc.body)
				}))
				defer server.Close()
				c, err := New(&conf.ApiConfig{APIHost: server.URL, Key: "test-token", NodeID: 7, NodeType: "vless", MachineID: machine})
				if err != nil {
					t.Fatal(err)
				}
				data := map[int][]string{1: {}}
				err = c.ReportNodeOnlineUsers(&data)
				if (err == nil) != tc.ok {
					t.Fatalf("accepted=%v, want %v; error=%v", err == nil, tc.ok, err)
				}
			})
		}
	}
}
