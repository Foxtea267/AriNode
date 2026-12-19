package hy2

import (
	"net"
	"testing"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/conf"
	"github.com/Foxtea267/AriNode/core"
	"github.com/Foxtea267/AriNode/limiter"
	"go.uber.org/zap"
)

func TestSourceRejectionCannotDisconnectAnotherSession(t *testing.T) {
	limiter.Init()
	const tag = "limited"
	users := []panel.UserInfo{{Id: 1, Uuid: "user", DeviceLimit: 2}}
	limiter.AddLimiter(tag, &conf.LimitConfig{}, users, nil)
	defer limiter.DeleteLimiter(tag)
	a := &V2bX{tag: tag}
	hook := &HookServer{Tag: tag, auth: a}
	h := &Hysteria2{Hy2nodes: map[string]Hysteria2node{tag: {Auth: a, TrafficLogger: hook}}}
	if _, err := h.AddUsers(&core.AddUsersParams{Tag: tag, Users: users}); err != nil {
		t.Fatal(err)
	}
	logger := serverLogger{auth: a, Tag: tag, logger: zap.NewNop()}
	peer := func(n byte) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(192, 0, 2, n), Port: 1234} }
	ok, first := a.Authenticate(peer(1), "user", 0)
	if !ok {
		t.Fatal("first denied")
	}
	ok, second := a.Authenticate(peer(2), "user", 0)
	if !ok {
		t.Fatal("second denied")
	}
	if ok, _ := a.Authenticate(peer(3), "user", 0); ok {
		t.Fatal("new peer exceeded quota")
	}
	logger.UDPRequest(peer(3), second, 10, "test")
	if !hook.LogTraffic(first, 1, 2) {
		t.Error("unrelated allowed session disconnected")
	}
	if hook.LogTraffic(second, 10, 20) {
		t.Error("rejected migration forwarded data")
	}
	rows, err := h.GetUserTrafficSlice(tag, true)
	if err != nil || len(rows) != 1 || rows[0].Upload != 1 || rows[0].Download != 2 {
		t.Fatal("denied transport altered billing")
	}
	hook.LogOnlineState(first, false)
	if hook.LogTraffic(first, 1, 1) {
		t.Fatal("closed session accepted")
	}
	if ok, _ := a.Authenticate(peer(3), "user", 0); !ok {
		t.Fatal("closed sessions retained capacity")
	}
}
