package limiter

import (
	"strings"
	"sync"
	"time"

	"github.com/Foxtea267/AriNode/common/sourceip"
	log "github.com/sirupsen/logrus"
)

func canonicalDeviceIP(ip string) string {
	return sourceip.Normalize(ip)
}

// Atomic local admission joins the panel's global IP set with this instance's
// recent and newly admitted IPs. A replica is not itself a user device.
func (l *Limiter) admitDeviceIP(user string, uid int, ip string, limit int) bool {
	if ip == "" {
		return false
	}
	v, _ := l.UserOnlineIP.LoadOrStore(user, new(sync.Map))
	local := v.(*sync.Map)
	_, localKnown := local.Load(ip)
	known := localKnown || l.activeDevices[user][ip] != nil || l.recent[uid][ip]
	// Never use an expired identity as proof of a known peer. Keep active
	// sessions working, but freeze new limited peers until a successful pull.
	if !known && limit > 0 && !l.snapshotAt.IsZero() && time.Since(l.snapshotAt) >= 5*time.Minute {
		return false
	}
	known = known || l.aliveIPs[uid][ip]
	if !known && limit > 0 && l.strictCounts && (l.snapshotAt.IsZero() || len(l.aliveIPs[uid]) < l.AliveList[uid]) {
		return false
	}
	if known || limit <= 0 {
		local.Store(ip, uid)
		return true
	}
	all := map[string]bool{}
	for address := range l.aliveIPs[uid] {
		all[address] = true
	}
	for address := range l.activeDevices[user] {
		all[address] = true
	}
	for address := range l.recent[uid] {
		all[address] = true
	}
	local.Range(func(key, _ any) bool { all[key.(string)] = true; return true })
	count := len(all)
	if l.AliveList[uid] > count {
		count = l.AliveList[uid]
	}
	if limit > 0 && !known && count >= limit {
		node, _, _ := strings.Cut(user, "|")
		log.WithFields(log.Fields{"node": node, "device_limit": limit, "observed_devices": count}).Debug("New device rejected at IP limit; existing replica clients remain allowed")
		return false
	}
	local.Store(ip, uid)
	return true
}

func (l *Limiter) SetAliveList(counts map[int]int, ips map[int][]string) {
	l.SetAliveSnapshot(counts, ips, time.Now())
}
func (l *Limiter) SetAliveSnapshot(counts map[int]int, ips map[int][]string, received time.Time) {
	l.aliveMu.Lock()
	l.snapshotAt = received
	defer l.aliveMu.Unlock()
	l.AliveList = make(map[int]int, len(counts))
	for uid, count := range counts {
		l.AliveList[uid] = count
	}
	l.aliveIPs = make(map[int]map[string]bool, len(ips))
	for uid, addresses := range ips {
		l.aliveIPs[uid] = make(map[string]bool, len(addresses))
		for _, ip := range addresses {
			if key := canonicalDeviceIP(ip); key != "" {
				l.aliveIPs[uid][key] = true
			}
		}
		// A partial identity list must not lower an authoritative count.
		l.AliveList[uid] = max(l.AliveList[uid], len(l.aliveIPs[uid]))
	}
}
func (l *Limiter) AllowedUserIDs() map[int]bool {
	allowed := make(map[int]bool)
	l.UserLimitInfo.Range(func(_, value any) bool { allowed[value.(*UserLimitInfo).UID] = true; return true })
	return allowed
}
