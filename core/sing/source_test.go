package sing

import (
	"context"
	"net"
	"testing"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/common/counter"
	"github.com/Foxtea267/AriNode/conf"
	"github.com/Foxtea267/AriNode/limiter"
	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
)

func TestSourceAdmissionAtHook(t *testing.T) {
	limiter.Init()
	const tag = "source-test"
	l := limiter.AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{{Id: 1, Uuid: "user", DeviceLimit: 1}}, nil)
	defer limiter.DeleteLimiter(tag)
	hook := new(HookServer)
	ctx := context.Background()
	m := adapter.InboundContext{Inbound: tag, User: "user", Source: M.ParseSocksaddr("192.0.2.1:1234"), Destination: M.ParseSocksaddr("blocked.example:443")}
	if err := l.UpdateRule(&panel.Rules{Match: []string{"blocked.example"}}); err != nil {
		t.Fatal(err)
	}
	raw, peer := net.Pipe()
	defer peer.Close()
	hook.RoutedConnection(ctx, raw, m, nil, nil).Close()
	if online, _ := l.GetOnlineDevice(); len(*online) != 0 {
		t.Error("denied route published an admission")
	}
	l.GetOnlineDevice()
	m.Destination = M.ParseSocksaddr("allowed.example:443")
	raw2, peer2 := net.Pipe()
	defer peer2.Close()
	stream := hook.RoutedConnection(ctx, raw2, m, nil, nil)
	defer stream.Close()
	pkt := func(ip string) *hookRatePacketConn {
		m.Source = M.ParseSocksaddr(ip)
		p := new(hookRatePacketConn)
		session := hook.RoutedPacketConnection(ctx, p, m, nil, nil)
		t.Cleanup(func() { session.Close() })
		return p
	}
	if !pkt("192.0.2.2:443").closed {
		t.Error("new UDP peer bypassed TCP limit")
	}
	if pkt("[::ffff:192.0.2.1]:2345").closed {
		t.Error("known UDP peer rejected")
	}
	if online, _ := l.GetOnlineDevice(); len(*online) != 1 {
		t.Error("wrong active count")
	}
	stream.Close()
	if !pkt("192.0.2.2:5555").closed {
		t.Error("one close forgot active peer")
	}
}

func TestSourceRevokedRouteNeverPublished(t *testing.T) {
	limiter.Init()
	const tag = "revoked-route"
	l := limiter.AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{{Id: 1, Uuid: "a", DeviceLimit: 1}}, nil)
	defer limiter.DeleteLimiter(tag)
	hook := new(HookServer)
	lease := routedUserCounterLease(func(*HookServer, string, string) (*counter.TrafficStorage, bool) { return nil, false })
	ctx := context.WithValue(context.Background(), routedUserCounterKey{}, lease)
	m := adapter.InboundContext{Inbound: tag, User: "a", Source: M.ParseSocksaddr("192.0.2.1:42")}
	p := new(hookRatePacketConn)
	hook.RoutedPacketConnection(ctx, p, m, nil, nil)
	if !p.closed {
		t.Fatal("revoked route not closed")
	}
	if online, _ := l.GetOnlineDevice(); len(*online) != 0 {
		t.Fatal("revoked route reported")
	}
	_, release := l.AcquireSource("revoked-route|a", "192.0.2.2")
	if release == nil {
		t.Fatal("revoked route retained quota")
	}
	release()
}
