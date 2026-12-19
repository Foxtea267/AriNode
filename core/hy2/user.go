package hy2

import (
	"fmt"
	"net"
	"strconv"
	"sync"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/common/counter"
	"github.com/Foxtea267/AriNode/common/format"
	vCore "github.com/Foxtea267/AriNode/core"
	"github.com/Foxtea267/AriNode/limiter"
	"github.com/apernet/hysteria/core/v2/server"
)

var _ server.Authenticator = &V2bX{}

type authenticatedUser struct {
	uid        int
	credential string
	id         string
	done       chan struct{}
}

type sourceSession struct {
	owner   string
	ip      string
	release func()
}
type V2bX struct {
	sessions    map[string]sourceSession
	nextSession uint64
	mutex       sync.RWMutex
	users       map[string]authenticatedUser
	active      map[string]authenticatedUser
	generation  uint64
	tag         string
	closed      bool
}

func (v *V2bX) Authenticate(addr net.Addr, auth string, _ uint64) (bool, string) {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	user, ok := v.users[auth]
	if !ok || v.closed {
		return false, ""
	}
	l, err := limiter.GetLimiter(v.tag)
	if err != nil {
		return false, ""
	}
	key, ip := format.UserTag(v.tag, auth), extractIPFromAddr(addr)
	info, exists := l.UserLimitInfo.Load(key)
	if !exists {
		return false, ""
	}
	// With no device policy, retain the SDK's existing generation ID and
	// request observations. Limited transports need independent decisions.
	if info.(*limiter.UserLimitInfo).DeviceLimit <= 0 {
		_, deny := l.CheckLimit(key, ip, false, true)
		if deny {
			return false, ""
		}
		return true, user.id
	}
	_, release := l.AcquireSource(key, ip)
	if release == nil {
		return false, ""
	}
	if v.sessions == nil {
		v.sessions = make(map[string]sourceSession)
	}
	v.nextSession++
	id := user.id + "/" + strconv.FormatUint(v.nextSession, 10)
	v.sessions[id] = sourceSession{user.id, ip, release}
	return true, id
}

// Caller holds mutex. Session IDs never double as billing keys.
func (v *V2bX) owner(id string) string {
	if s, ok := v.sessions[id]; ok {
		return s.owner
	}
	return id
}

func (v *V2bX) release(id string) {
	if s, ok := v.sessions[id]; ok {
		delete(v.sessions, id)
		s.release()
	}
}

// This SDK supplies RemoteAddr on requests but only AuthID on payloads.
// A rejected address change invalidates just that transport's AuthID.
func (v *V2bX) observe(id string, addr net.Addr) {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	user, ok := v.active[v.owner(id)]
	if !ok {
		return
	}
	s, limited := v.sessions[id]
	ip := extractIPFromAddr(addr)
	if limited && s.ip == ip {
		return
	}
	l, err := limiter.GetLimiter(v.tag)
	if err != nil {
		v.release(id)
		return
	}
	key := format.UserTag(v.tag, user.credential)
	if !limited {
		l.CheckLimit(key, ip, false, true)
		return
	}
	_, release := l.AcquireSource(key, ip)
	v.release(id)
	if release != nil {
		v.sessions[id] = sourceSession{user.id, ip, release}
	}
}

func (v *V2bX) close() {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	v.closed = true
	for id := range v.sessions {
		v.release(id)
	}
	for _, entry := range v.active {
		close(entry.done)
	}
	clear(v.users)
	clear(v.active)
}

func (h *Hysteria2) AddUsers(p *vCore.AddUsersParams) (int, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n, ok := h.Hy2nodes[p.Tag]
	if !ok {
		return 0, fmt.Errorf("Hysteria2 node not found")
	}
	auth := n.Auth
	auth.mutex.Lock()
	defer auth.mutex.Unlock()
	for _, u := range p.Users {
		if u.Uuid == "" || u.Id <= 0 {
			return 0, fmt.Errorf("invalid Hysteria2 user")
		}
		if current, exists := auth.users[u.Uuid]; exists && current.uid != u.Id {
			return 0, fmt.Errorf("Hysteria2 user must be removed before reassigning its credential")
		}
	}
	if auth.users == nil {
		auth.users = make(map[string]authenticatedUser)
		auth.active = make(map[string]authenticatedUser)
	}
	for _, u := range p.Users {
		if _, exists := auth.users[u.Uuid]; exists {
			continue
		}
		auth.generation++
		entry := authenticatedUser{uid: u.Id, credential: u.Uuid, id: strconv.FormatUint(auth.generation, 10), done: make(chan struct{})}
		auth.users[u.Uuid], auth.active[entry.id] = entry, entry
	}
	return len(p.Users), nil
}

func (h *Hysteria2) DelUsers(users []panel.UserInfo, tag string, _ *panel.NodeInfo) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n, ok := h.Hy2nodes[tag]
	if !ok {
		return fmt.Errorf("Hysteria2 node not found")
	}
	hook := n.TrafficLogger.(*HookServer)
	auth := n.Auth
	auth.mutex.Lock()
	revoked := make(map[string]bool)
	for _, u := range users {
		entry, exists := auth.users[u.Uuid]
		if !exists {
			continue
		}
		delete(auth.users, u.Uuid)
		delete(auth.active, entry.id)
		close(entry.done)
		revoked[entry.id] = true
		if value, ok := hook.Counter.Load(tag); ok {
			traffic := value.(*counter.TrafficCounter)
			if counts, ok := traffic.Counters.Load(entry.id); ok {
				up, down := counts.(*counter.TrafficStorage).Snapshot(true)
				hook.retired.Add(entry.uid, up, down)
				traffic.Delete(entry.id)
			}
		}
	}
	for id, s := range auth.sessions {
		if revoked[s.owner] {
			auth.release(id)
		}
	}
	auth.mutex.Unlock()
	hook.closeRevokedStreams(revoked)
	return nil
}

func (h *Hysteria2) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n, ok := h.Hy2nodes[tag]
	if !ok {
		return nil, nil
	}
	auth := n.Auth
	auth.mutex.Lock()
	defer auth.mutex.Unlock()
	hook := n.TrafficLogger.(*HookServer)
	totals := make(map[int]panel.UserTraffic)
	merge := func(uid int, up, down int64) {
		if uid == 0 || (up == 0 && down == 0) {
			return
		}
		t := totals[uid]
		t.UID, t.Upload, t.Download = uid, t.Upload+up, t.Download+down
		totals[uid] = t
	}
	for _, t := range hook.retired.Snapshot(reset) {
		merge(t.UID, t.Upload, t.Download)
	}
	if v, ok := hook.Counter.Load(tag); ok {
		v.(*counter.TrafficCounter).Counters.Range(func(key, value any) bool {
			entry, active := auth.active[key.(string)]
			if !active {
				return true
			}
			counts := value.(*counter.TrafficStorage)
			up, down := counts.Snapshot(false)
			if up+down > hook.ReportMinTrafficBytes {
				if reset {
					up, down = counts.Snapshot(true)
				}
				merge(entry.uid, up, down)
			}
			return true
		})
	}
	var result []panel.UserTraffic
	for _, t := range totals {
		result = append(result, t)
	}
	return result, nil
}
