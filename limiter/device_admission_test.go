package limiter

import (
	"fmt"
	"testing"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/conf"
)

func TestClosedDeviceAdmissionsDoNotReappearOnNextReport(t *testing.T) {
	Init()
	const tag, key = "closed-before-report", "closed-before-report|user"
	l := AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{{Id: 1, Uuid: "user"}}, nil)
	defer DeleteLimiter(tag)
	for i := 1; i <= 8; i++ {
		ip := fmt.Sprintf("192.0.2.%d", i)
		if _, rejected := l.CheckLimit(key, ip, true, true); rejected {
			t.Fatal("test session rejected")
		}
		first := l.TrackDeviceIP(key, ip)
		second := l.TrackDeviceIP(key, ip)
		first()
		second()
		first()
	}
	// No intervening report consumed the initial admission records. All
	// real sessions have closed, so these eight IPs are no longer online.
	online, err := l.GetOnlineDevice()
	if err != nil || len(*online) != 0 {
		t.Fatalf("closed sessions returned as online: devices=%v err=%v", online, err)
	}
}

func TestClosingOldSessionDoesNotForgetLivePeerOrRenewedUser(t *testing.T) {
	Init()
	const tag, key = "close-peer", "close-peer|user"
	users := []panel.UserInfo{{Id: 1, Uuid: "user", DeviceLimit: 1}}
	l := AddLimiter(tag, &conf.LimitConfig{}, users, nil)
	defer DeleteLimiter(tag)
	l.CheckLimit(key, "192.0.2.1", true, true)
	first := l.TrackDeviceIP(key, "192.0.2.1")
	second := l.TrackDeviceIP(key, "192.0.2.1")
	first()
	if online, _ := l.GetOnlineDevice(); len(*online) != 1 {
		t.Fatal("one close removed a live peer from device reporting")
	}
	// Authentication may run again while the long connection is open.
	l.CheckLimit(key, "192.0.2.1", true, true)
	second()
	if online, _ := l.GetOnlineDevice(); len(*online) != 0 {
		t.Fatal("later admission kept a closed long connection online")
	}
	if _, reject := l.CheckLimit(key, "192.0.2.2", true, true); reject {
		t.Fatal("closed local session still occupies the device limit")
	}
	old := l.TrackDeviceIP(key, "192.0.2.2")
	l.UpdateUser(tag, users, users)
	l.CheckLimit(key, "192.0.2.2", true, true)
	next := l.TrackDeviceIP(key, "192.0.2.2")
	old()
	if online, _ := l.GetOnlineDevice(); len(*online) != 1 {
		t.Fatal("old generation removed the renewed user's device")
	}
	next()
}
