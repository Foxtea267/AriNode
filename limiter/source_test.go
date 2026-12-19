package limiter

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/conf"
)

func TestSourceEpochAndPorts(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "same", DeviceLimit: 1}}
	l := AddLimiter("n", &conf.LimitConfig{}, users, nil)
	defer DeleteLimiter("n")
	l.CheckLimit("n|same", "192.0.2.1:1024", true, true)
	if _, r := l.CheckLimit("n|same", "[::ffff:192.0.2.1]:2048", true, true); r {
		t.Error("source port changed identity")
	}
	l.GetOnlineDevice()
	l.UpdateUser("n", users, users)
	if _, r := l.CheckLimit("n|same", "192.0.2.2", true, true); r {
		t.Error("old UID snapshot blocked new generation")
	}
}

func TestSourceRelayAmbiguityAndDegradation(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u", DeviceLimit: 3}}
	l := AddLimiter("relay", &conf.LimitConfig{}, users, nil)
	defer DeleteLimiter("relay")
	// Same source via different nodes/ports is one peer, not proof of one device.
	l.SetAliveList(map[int]int{1: 2}, map[int][]string{1: {"192.0.2.1", "[::ffff:192.0.2.1]:42", "2001:db8:0::1"}})
	for _, ip := range []string{"192.0.2.1:23", "192.0.2.1:456", "[2001:db8::1]:789", "192.0.2.3"} {
		_, close := l.AcquireSource("relay|u", ip)
		if close == nil {
			t.Fatal("expected known peer or available slot")
		}
		defer close()
	}
	if _, done := l.AcquireSource("relay|u", "192.0.2.4"); done != nil {
		t.Fatal("fourth relay allowed at capacity")
	}
	if online, _ := l.GetOnlineDevice(); len(*online) != 3 {
		t.Fatal("peer cardinality")
	}
	t.Log("physical device identity unsupported behind NAT and relays")
}

func TestSourceConcurrentLimitsAndExpiry(t *testing.T) {
	Init()
	for _, limit := range []int{0, 1, 3, 6} {
		tag := fmt.Sprint(limit)
		l := AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{{Id: 1, Uuid: "u", DeviceLimit: limit}}, nil)
		var accepted atomic.Int32
		var wg sync.WaitGroup
		done := make(chan func(), 32)
		for i := 1; i <= 32; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, release := l.AcquireSource(tag+"|u", fmt.Sprintf("192.0.2.%d", i))
				if release != nil {
					accepted.Add(1)
					done <- release
				}
			}(i)
		}
		wg.Wait()
		close(done)
		want := limit
		if limit == 0 {
			want = 32
		}
		if int(accepted.Load()) != want {
			t.Fatalf("limit=%d accepted=%d", limit, accepted.Load())
		}
		l.GetOnlineDevice()
		for release := range done {
			release()
			release()
		}
		if online, _ := l.GetOnlineDevice(); len(*online) != 0 {
			t.Fatal("leaked")
		}
		DeleteLimiter(tag)
	}
	for _, strict := range []bool{true, false} {
		l := AddLimiter("s", &conf.LimitConfig{RequireDeviceIdentities: strict}, []panel.UserInfo{{Id: 1, Uuid: "u", DeviceLimit: 3}}, nil)
		key := "s|u"
		l.SetAliveList(map[int]int{1: 3}, nil)
		if _, done := l.AcquireSource(key, "192.0.2.1"); done != nil {
			t.Fatal("count only at capacity")
		}
		l.SetAliveList(map[int]int{1: 2}, nil)
		_, release := l.AcquireSource(key, "192.0.2.1")
		if (release == nil) != strict {
			t.Fatal("wrong count policy")
		}
		if release != nil {
			release()
		}
		l.SetAliveList(map[int]int{}, nil)
		_, release = l.AcquireSource(key, "192.0.2.2")
		if release == nil {
			t.Fatal("failed open slot")
		}
		l.SetAliveSnapshot(map[int]int{1: 1}, map[int][]string{1: {"192.0.2.1"}}, time.Now().Add(-300*time.Second))
		if _, done := l.AcquireSource(key, "192.0.2.1"); done != nil {
			t.Fatal("trusted stale identity")
		}
		_, again := l.AcquireSource(key, "192.0.2.2")
		if again == nil {
			t.Fatal("active peer lost")
		}
		again()
		release()
		l.SetAliveList(map[int]int{}, nil)
		if _, done := l.AcquireSource(key, "192.0.2.1"); done == nil {
			t.Fatal("fresh snapshot did not recover")
		} else {
			done()
		}
		DeleteLimiter("s")
	}
}

func TestSourceRevokeAndChangedLimit(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "same", DeviceLimit: 3}}
	l := AddLimiter("n", &conf.LimitConfig{}, users, nil)
	defer DeleteLimiter("n")
	_, old := l.AcquireSource("n|same", "192.0.2.1")
	l.GetOnlineDevice()
	l.UpdateUser("n", nil, users)
	if _, release := l.AcquireSource("n|same", "192.0.2.1"); release != nil {
		t.Fatal("deleted user bypass")
	}
	users[0].DeviceLimit = 1
	l.UpdateUser("n", users, nil)
	_, active := l.AcquireSource("n|same", "192.0.2.2")
	if active == nil {
		t.Fatal("reinstated credential blocked by previous history")
	}
	old()
	if _, release := l.AcquireSource("n|same", "192.0.2.3"); release != nil {
		t.Fatal("new quota ignored")
	}
	active()
}
