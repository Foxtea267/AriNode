package panel

import (
	"bytes"
	stdjson "encoding/json"
	"encoding/json/v2"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Foxtea267/AriNode/common/sourceip"
	"github.com/vmihailenco/msgpack/v5"
)

type OnlineUser struct {
	Established bool
	Epoch       string `json:"-"`
	UID         int
	IP          string
}

type UserInfo struct {
	Id          int    `json:"id" msgpack:"id"`
	Uuid        string `json:"uuid" msgpack:"uuid"`
	SpeedLimit  int    `json:"speed_limit" msgpack:"speed_limit"`
	DeviceLimit int    `json:"device_limit" msgpack:"device_limit"`
}

type UserListBody struct {
	Users []UserInfo `json:"users" msgpack:"users"`
}

type AliveMap struct {
	Version int              `json:"source_version,omitempty"`
	Alive   map[int]int      `json:"alive"`
	IPs     map[int][]string `json:"ips,omitempty"`
}

// Retry the full snapshot if applying a fetched user list to the core fails.
// Otherwise the next 304 could leave revoked credentials installed indefinitely.
func (c *Client) InvalidateUserCache() { c.userEtag = "" }

// GetUserList will pull user from v2board
func (c *Client) GetUserList() ([]UserInfo, error) {
	path := c.endpoint("user")
	r, err := c.client.R().
		SetHeader("If-None-Match", c.userEtag).
		SetHeader("X-Response-Format", "msgpack").
		SetDoNotParseResponse(true).
		Get(path)
	if err != nil {
		return nil, panelRequestError(path, err)
	}
	if r == nil || r.RawResponse == nil {
		return nil, fmt.Errorf("panel request %s returned no response body", safeEndpoint(path))
	}
	defer r.RawResponse.Body.Close()

	if r.StatusCode() == 304 {
		return nil, nil
	}

	if err = c.checkResponse(r, path, err); err != nil {
		return nil, err
	}
	userlist := &UserListBody{}
	if strings.Contains(r.Header().Get("Content-Type"), "application/x-msgpack") {
		decoder := msgpack.NewDecoder(r.RawResponse.Body)
		if err := decoder.Decode(userlist); err != nil {
			return nil, fmt.Errorf("decode user list error: invalid msgpack response")
		}
		if _, err := decoder.PeekCode(); err != io.EOF {
			return nil, fmt.Errorf("decode user list error: trailing msgpack data")
		}
	} else {
		if err := json.UnmarshalRead(r.RawResponse.Body, userlist); err != nil {
			return nil, fmt.Errorf("decode user list error: invalid JSON response")
		}
	}
	// Only an explicit empty list revokes everyone. An error envelope or a
	// truncated body must never be applied as an authoritative snapshot.
	if userlist.Users == nil {
		return nil, fmt.Errorf("decode user list error: missing users array")
	}
	seen := make(map[string]struct{}, len(userlist.Users))
	for _, user := range userlist.Users {
		if user.Id <= 0 || strings.TrimSpace(user.Uuid) == "" || user.SpeedLimit < 0 || user.DeviceLimit < 0 {
			return nil, fmt.Errorf("decode user list error: invalid user record")
		}
		if _, duplicate := seen[user.Uuid]; duplicate {
			return nil, fmt.Errorf("decode user list error: duplicate user credential")
		}
		seen[user.Uuid] = struct{}{}
	}
	c.userEtag = r.Header().Get("ETag")
	return userlist.Users, nil
}

// An absent count map is not proof that everyone is offline. Identity
// enrichment may refine a count, never erase or lower a positive one.
func (a *AliveMap) valid() bool {
	if a.Alive == nil {
		return false
	}
	for id, n := range a.Alive {
		if id <= 0 || n < 0 {
			return false
		}
	}
	for id, peers := range a.IPs {
		if id <= 0 || peers == nil {
			return false
		}
		seen := map[string]bool{}
		var ips []string
		for _, raw := range peers {
			ip := sourceip.Normalize(raw)
			if ip == "" {
				return false
			}
			if !seen[ip] {
				ips = append(ips, ip)
				seen[ip] = true
			}
		}
		a.IPs[id] = ips
		if a.Alive[id] < len(ips) {
			a.Alive[id] = len(ips)
		}
	}
	return true
}

func (c *Client) enrich(alive *AliveMap) string {
	rich, err := c.client.R().Get("/api/v1/arinode/devices/alivelist")
	if err != nil || rich == nil {
		return "unavailable"
	}
	switch rich.StatusCode() {
	case 404, 405:
		return "missing"
	case 401, 403:
		return "forbidden"
	case 200:
	default:
		return "unavailable"
	}
	var devices AliveMap
	if json.Unmarshal(rich.Body(), &devices) != nil || !devices.valid() || devices.IPs == nil {
		return "invalid"
	}
	for uid, n := range alive.Alive {
		if n > 0 && (len(devices.IPs[uid]) < n || devices.Alive[uid] != len(devices.IPs[uid])) {
			return "incomplete"
		}
	}
	*alive = devices
	return "identities"
}

// GetUserAlive will fetch the alive_ip count for users
func (c *Client) GetUserAlive() (map[int]int, error) {
	// Publish only a complete successful snapshot. A transport/TLS error must
	// not clear the last valid device-limit state while other APIs are down.
	c.AliveStatus = "unavailable"
	if !c.AliveAt.IsZero() && time.Since(c.AliveAt) >= 5*time.Minute {
		c.AliveStatus = "stale"
	}
	alive := &AliveMap{}
	path := c.endpoint("alivelist")
	if c.Cluster != nil {
		path = clusterBase + "alivelist"
	}
	r, err := c.client.R().
		SetHeader("X-AriNode-Sources", "1").
		ForceContentType("application/json").
		Get(path)
	if err != nil {
		if c.Cluster != nil {
			return nil, fmt.Errorf("cluster alive list is unavailable")
		}
		return nil, panelRequestError(path, err)
	}
	if r == nil || r.StatusCode() >= 399 {
		if c.Cluster != nil {
			return nil, fmt.Errorf("cluster alive list is unavailable")
		}
		if r == nil {
			return nil, fmt.Errorf("panel request %s failed: empty response", safeEndpoint(path))
		}
		// Some legacy panels have no native device-count endpoint. Preserve
		// their cold-start behavior only for an explicitly missing API; never
		// replace a previously published snapshot or hide TLS/auth failures.
		if (r.StatusCode() == 404 || r.StatusCode() == 405) && (c.AliveMap == nil || c.AliveMap.Alive == nil) {
			c.AliveStatus = "legacy-missing"
			return map[int]int{}, nil
		}
		return nil, fmt.Errorf("panel request %s failed: HTTP %d", safeEndpoint(path), r.StatusCode())
	}
	if err := json.Unmarshal(r.Body(), alive); err != nil || !alive.valid() {
		return nil, fmt.Errorf("panel request %s failed: invalid alive list", safeEndpoint(path))
	}
	if (c.Cluster != nil || alive.Version == 1) && alive.IPs == nil {
		return nil, fmt.Errorf("identity snapshot is missing required fields")
	}

	c.AliveStatus = "identities"
	if len(alive.Alive) == 0 {
		c.AliveStatus = "empty"
	} else if alive.IPs == nil {
		reason := c.enrich(alive)
		c.AliveStatus = "count-only/" + reason
		if alive.IPs != nil {
			c.AliveStatus = "identities"
		}
	}
	if c.Cluster == nil && alive.Version == 1 && alive.IPs != nil {
		c.DeviceVersion.Store(true)
	}
	c.AliveAt = time.Now()
	c.AliveMap = alive
	c.AliveIPs = alive.IPs
	return c.AliveMap.Alive, nil
}

type UserTraffic struct {
	UID      int
	Upload   int64
	Download int64
}

// ReportUserTraffic reports the user traffic
func (c *Client) ReportUserTraffic(userTraffic []UserTraffic) error {
	data := make(map[int][]int64, len(userTraffic))
	for i := range userTraffic {
		row := userTraffic[i]
		if t := data[row.UID]; t != nil {
			t[0] += row.Upload
			t[1] += row.Download
		} else {
			data[row.UID] = []int64{row.Upload, row.Download}
		}
	}
	path := c.endpoint("push")
	r, err := c.client.R().
		SetBody(data).
		ForceContentType("application/json").
		Post(path)
	err = c.checkResponse(r, path, err)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) ReportNodeOnlineUsers(data *map[int][]string) error {
	return c.sendOnline("alive", data)
}

// Use a separate route so an older panel cannot interpret a versioned
// envelope as a native UID map. Never replay on the legacy path after error.
func (c *Client) ReportSources(data map[int][]string, epochs map[int]string) error {
	if !c.DeviceVersion.Load() {
		return c.ReportNodeOnlineUsers(&data)
	}
	return c.sendOnline("alive-v1", map[string]any{"alive": data, "epochs": epochs, "observed_ms": time.Now().UnixMilli()})
}
func (c *Client) sendOnline(action string, data any) error {
	path := c.endpoint(action)
	r, err := c.client.R().
		SetBody(data).
		ForceContentType("application/json").
		Post(path)
	err = c.checkResponse(r, path, err)
	if err != nil {
		return err
	}
	// A successful transport can still be a login page or a panel failure
	// envelope. Never forget pending offline clears without a real ACK.
	body := bytes.TrimSpace(r.Body())
	if bytes.Equal(body, []byte("true")) {
		return nil // legacy UniProxy acknowledgement
	}
	var ack struct {
		Data  bool               `json:"data"`
		Code  *int               `json:"code"`
		Error stdjson.RawMessage `json:"error"`
	}
	if stdjson.Unmarshal(body, &ack) != nil || !ack.Data || (ack.Code != nil && *ack.Code != 0) ||
		(len(ack.Error) != 0 && !bytes.Equal(ack.Error, []byte("null"))) {
		return fmt.Errorf("panel request %s failed: online device report was not acknowledged", safeEndpoint(path))
	}
	return nil
}
