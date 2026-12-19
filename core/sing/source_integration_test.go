//go:build with_quic && with_grpc

package sing

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/conf"
	"github.com/Foxtea267/AriNode/core"
	"github.com/Foxtea267/AriNode/limiter"
	M "github.com/sagernet/sing/common/metadata"
)

// The initial SS packet can already be buffered by the time the tracker
// runs. Check receipt at the destination, not just the client's timeout.
func TestSourceShadowsocksPacketAtCapacity(t *testing.T) {
	const tag = "ss-source"
	const password = "11111111-1111-4111-8111-111111111111"
	const cipher = "aes-128-gcm"
	limiter.Init()
	users := []panel.UserInfo{{Id: 1, Uuid: password, DeviceLimit: 1}}
	l := limiter.AddLimiter(tag, &conf.LimitConfig{}, users, nil)
	defer limiter.DeleteLimiter(tag)
	sc := conf.NewSingConfig()
	sc.LogConfig.Disabled = true
	engine, err := New(&conf.CoreConfig{SingConfig: sc})
	if err != nil {
		t.Fatal(err)
	}
	server := engine.(*Sing)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	portProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portProbe.Addr().(*net.TCPAddr).Port
	portProbe.Close()
	info := &panel.NodeInfo{Type: "shadowsocks", Common: &panel.CommonNode{ServerPort: port}, Shadowsocks: &panel.ShadowsocksNode{Cipher: cipher}}
	if err := server.AddNode(tag, info, &conf.Options{ListenIP: "127.0.0.1", SingOptions: conf.NewSingOptions(), CertConfig: conf.NewCertConfig()}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.AddUsers(&core.AddUsersParams{Tag: tag, NodeInfo: info, Users: users}); err != nil {
		t.Fatal(err)
	}
	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	for _, allowed := range []bool{false, true} {
		ip := "192.0.2.1"
		if allowed {
			ip = "127.0.0.1"
		}
		l.SetAliveList(map[int]int{1: 1}, map[int][]string{1: {ip}})
		client := protocolClient(t, map[string]any{"type": "shadowsocks", "server": "127.0.0.1", "server_port": port, "method": cipher, "password": password})
		pkt, err := client.Outbound().Default().ListenPacket(context.Background(), M.ParseSocksaddr(target.LocalAddr().String()))
		if err != nil {
			t.Fatal(err)
		}
		defer pkt.Close()
		payload := "denied"
		if allowed {
			payload = "accepted"
		}
		if _, err = pkt.WriteTo([]byte(payload), target.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 128)
		target.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := target.ReadFrom(buf)
		if allowed {
			if err != nil || string(buf[:n]) != payload {
				t.Fatalf("known peer delivery failed: %v", err)
			}
		} else if e, ok := err.(net.Error); !ok || !e.Timeout() {
			t.Fatal("denied datagram reached destination")
		}
	}
}
