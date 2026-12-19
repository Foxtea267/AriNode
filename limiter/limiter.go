package limiter

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/netip"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/common/format"
	"github.com/Foxtea267/AriNode/conf"
	"github.com/juju/ratelimit"
)

var limitLock sync.RWMutex
var limiter map[string]*Limiter

func Init() {
	limitLock.Lock()
	defer limitLock.Unlock()
	limiter = map[string]*Limiter{}
}

type Limiter struct {
	userMu        sync.Mutex // serializes credential and speed bucket changes
	aliveMu       sync.RWMutex
	aliveIPs      map[int]map[string]bool
	activeDevices map[string]map[string]*deviceSession
	ruleMu        sync.RWMutex
	DomainRules   []*regexp.Regexp
	IPRules       []netip.Prefix
	ProtocolRules []string
	SpeedLimit    int
	UserOnlineIP  *sync.Map               // Key: TagUUID, value: {Key: Ip, value: Uid}
	recent        map[int]map[string]bool // previous report, indexed per UID
	snapshotAt    time.Time
	strictCounts  bool
	UUIDtoUID     map[string]int // Key: UUID, value: Uid
	UserLimitInfo *sync.Map      // Key: TagUUID value: UserLimitInfo
	SpeedLimiter  *sync.Map      // key: TagUUID, value: *ratelimit.Bucket
	AliveList     map[int]int    // Key: Uid, value: alive_ip
}

// Opaque credential generation, never an IP substitute or device ID.
func sourceEpoch(u panel.UserInfo) string {
	mac := hmac.New(sha256.New, []byte(u.Uuid))
	mac.Write([]byte("arinode-source-v1/" + strconv.Itoa(u.Id)))
	return hex.EncodeToString(mac.Sum(nil))
}

type UserLimitInfo struct {
	epoch             string
	UID               int
	SpeedLimit        int
	DeviceLimit       int
	DynamicSpeedLimit int
	ExpireTime        int64
}

func AddLimiter(tag string, l *conf.LimitConfig, users []panel.UserInfo, aliveList map[int]int) *Limiter {
	info := &Limiter{
		SpeedLimit:    l.SpeedLimit,
		UserOnlineIP:  new(sync.Map),
		UserLimitInfo: new(sync.Map),
		SpeedLimiter:  new(sync.Map),
		AliveList:     maps.Clone(aliveList),
		recent:        make(map[int]map[string]bool),
		strictCounts:  l.RequireDeviceIdentities,
		activeDevices: make(map[string]map[string]*deviceSession),
	}
	uuidmap := make(map[string]int)
	for i := range users {
		uuidmap[users[i].Uuid] = users[i].Id
		userLimit := &UserLimitInfo{epoch: sourceEpoch(users[i])}
		userLimit.UID = users[i].Id
		if users[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = users[i].SpeedLimit
		}
		if users[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = users[i].DeviceLimit
		}
		info.UserLimitInfo.Store(format.UserTag(tag, users[i].Uuid), userLimit)
	}
	info.UUIDtoUID = uuidmap
	limitLock.Lock()
	limiter[tag] = info
	limitLock.Unlock()
	return info
}

func GetLimiter(tag string) (info *Limiter, err error) {
	limitLock.RLock()
	info, ok := limiter[tag]
	limitLock.RUnlock()
	if !ok {
		return nil, errors.New("not found")
	}
	return info, nil
}

func DeleteLimiter(tag string) {
	limitLock.Lock()
	delete(limiter, tag)
	limitLock.Unlock()
}

func (l *Limiter) UpdateUser(tag string, added []panel.UserInfo, deleted []panel.UserInfo) {
	l.userMu.Lock()
	defer l.userMu.Unlock()
	l.aliveMu.Lock()
	defer l.aliveMu.Unlock()
	for i := range deleted {
		l.UserLimitInfo.Delete(format.UserTag(tag, deleted[i].Uuid))
		l.UserOnlineIP.Delete(format.UserTag(tag, deleted[i].Uuid))
		l.SpeedLimiter.Delete(format.UserTag(tag, deleted[i].Uuid))
		delete(l.UUIDtoUID, deleted[i].Uuid)
		delete(l.recent, deleted[i].Id)
		delete(l.activeDevices, format.UserTag(tag, deleted[i].Uuid))
		delete(l.AliveList, deleted[i].Id)
		delete(l.aliveIPs, deleted[i].Id)
	}
	for i := range added {
		userLimit := &UserLimitInfo{
			UID:   added[i].Id,
			epoch: sourceEpoch(added[i]),
		}
		if added[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = added[i].SpeedLimit
			userLimit.ExpireTime = 0
		}
		if added[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = added[i].DeviceLimit
		}
		l.UserLimitInfo.Store(format.UserTag(tag, added[i].Uuid), userLimit)
		l.SpeedLimiter.Delete(format.UserTag(tag, added[i].Uuid))
		l.UUIDtoUID[added[i].Uuid] = added[i].Id
	}
}

func (l *Limiter) UpdateDynamicSpeedLimit(tag, uuid string, limit int, expire time.Time) error {
	l.userMu.Lock()
	defer l.userMu.Unlock()
	key := format.UserTag(tag, uuid)
	if v, ok := l.UserLimitInfo.Load(key); ok {
		info := v.(*UserLimitInfo)
		info.DynamicSpeedLimit = limit
		info.ExpireTime = expire.Unix()
		l.SpeedLimiter.Delete(key)
	} else {
		return errors.New("not found")
	}
	return nil
}

func (l *Limiter) CheckLimit(taguuid string, ip string, isTcp bool, noSSUDP bool) (Bucket *ratelimit.Bucket, Reject bool) {
	l.userMu.Lock()
	defer l.userMu.Unlock()
	if noSSUDP {
		l.aliveMu.Lock()
		defer l.aliveMu.Unlock()
		ip = canonicalDeviceIP(ip)
	}
	return l.checkLocked(taguuid, ip, noSSUDP)
}

// AcquireSource admits and pins a routed source in one critical section. A
// report, concurrent close or credential replacement cannot split the two.
// A nil release means denial. The shared speed bucket can legitimately be nil.
func (l *Limiter) AcquireSource(user, ip string) (*ratelimit.Bucket, func()) {
	ip = canonicalDeviceIP(ip)
	l.userMu.Lock()
	defer l.userMu.Unlock()
	l.aliveMu.Lock()
	defer l.aliveMu.Unlock()
	b, denied := l.checkLocked(user, ip, true)
	if denied {
		return nil, nil
	}
	return b, l.trackLocked(user, ip)
}

func (l *Limiter) checkLocked(taguuid, ip string, noSSUDP bool) (Bucket *ratelimit.Bucket, Reject bool) {

	// check and gen speed limit Bucket
	nodeLimit := l.SpeedLimit
	userLimit := 0
	deviceLimit := 0
	var uid int
	if v, ok := l.UserLimitInfo.Load(taguuid); ok {
		u := v.(*UserLimitInfo)
		deviceLimit = u.DeviceLimit
		uid = u.UID
		if u.ExpireTime != 0 && u.ExpireTime <= time.Now().Unix() {
			u.DynamicSpeedLimit = 0
			u.ExpireTime = 0
			l.SpeedLimiter.Delete(taguuid)
		}
		userLimit = determineSpeedLimit(u.SpeedLimit, u.DynamicSpeedLimit)
	} else {
		return nil, true
	}
	if noSSUDP {
		if !l.admitDeviceIP(taguuid, uid, ip, deviceLimit) {
			return nil, true
		}
	}

	limit := int64(determineSpeedLimit(nodeLimit, userLimit)) * 1000000 / 8 // If you need the Speed limit
	if limit > 0 {
		if v, ok := l.SpeedLimiter.Load(taguuid); ok {
			return v.(*ratelimit.Bucket), false
		}
		Bucket = ratelimit.NewBucketWithQuantum(time.Second, limit, limit) // Byte/s
		l.SpeedLimiter.Store(taguuid, Bucket)
		return Bucket, false
	} else {
		return nil, false
	}
}

func (l *Limiter) GetOnlineDevice() (*[]panel.OnlineUser, error) {
	l.aliveMu.Lock()
	defer l.aliveMu.Unlock()
	var onlineUser []panel.OnlineUser
	l.recent = make(map[int]map[string]bool)
	seen := make(map[deviceIdentity]bool)
	collect := func(user, ip string, uid int) {
		info, ok := l.UserLimitInfo.Load(user)
		if !ok || info.(*UserLimitInfo).UID != uid {
			return
		}
		key := deviceIdentity{UID: uid, IP: ip}
		if !seen[key] {
			seen[key] = true
			if l.recent[uid] == nil {
				l.recent[uid] = map[string]bool{}
			}
			l.recent[uid][ip] = true
			session := l.activeDevices[user][ip]
			established := session != nil && session.seen
			if session != nil {
				session.seen = true
			}
			onlineUser = append(onlineUser, panel.OnlineUser{UID: uid, IP: ip, Established: established, Epoch: info.(*UserLimitInfo).epoch})
		}
	}
	l.UserOnlineIP.Range(func(key, value interface{}) bool {
		taguuid := key.(string)
		ipMap := value.(*sync.Map)
		ipMap.Range(func(key, value interface{}) bool {
			uid := value.(int)
			ip := key.(string)
			collect(taguuid, ip, uid)
			return true
		})
		l.UserOnlineIP.Delete(taguuid) // Reset online device
		return true
	})
	// A connection may stay alive for hours without another authentication or
	// routed request. Keep its actual IP, never every historical IP of its UID.
	for user, addresses := range l.activeDevices {
		for ip, session := range addresses {
			collect(user, ip, session.uid)
		}
	}

	return &onlineUser, nil
}

// Filter revoked generations out of a pending cluster presence payload.
// Never modify its traffic, receipt ID or other users.
func (l *Limiter) CurrentEpochs() map[int]string {
	l.aliveMu.RLock()
	defer l.aliveMu.RUnlock()
	epochs := make(map[int]string)
	l.UserLimitInfo.Range(func(_, v any) bool { u := v.(*UserLimitInfo); epochs[u.UID] = u.epoch; return true })
	return epochs
}

type UserIpList struct {
	Uid    int      `json:"Uid"`
	IpList []string `json:"Ips"`
}
