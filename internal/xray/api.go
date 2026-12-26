package xray

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xtls/xray-core/app/proxyman"
	handler "github.com/xtls/xray-core/app/proxyman/command"
	stats "github.com/xtls/xray-core/app/stats/command"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	hyaccount "github.com/xtls/xray-core/proxy/hysteria/account"
	"github.com/xtls/xray-core/proxy/socks"
	"github.com/xtls/xray-core/proxy/vless"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// API is a client for Xray's HandlerService and StatsService on 127.0.0.1.
type API struct {
	conn    *grpc.ClientConn
	handler handler.HandlerServiceClient
	stats   stats.StatsServiceClient
}

// DialAPI connects to the Xray API (the connection is lazy; calls fail until Xray is up).
func DialAPI(addr string) (*API, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &API{conn: conn, handler: handler.NewHandlerServiceClient(conn), stats: stats.NewStatsServiceClient(conn)}, nil
}

// Close closes the connection.
func (a *API) Close() error { return a.conn.Close() }

// WaitReady polls the API until it answers or ctx ends.
func (a *API) WaitReady(ctx context.Context) error {
	// A new local process can be ready long before the old connection's backoff expires.
	a.conn.ResetConnectBackoff()
	for {
		_, err := a.stats.GetSysStats(ctx, &stats.SysStatsRequest{})
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("xray api not ready: %w", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// AddVLESSUser adds a user to an inbound without restarting Xray.
// Adding an email that already exists is treated as success.
func (a *API) AddVLESSUser(ctx context.Context, tag, email, uuid, flow string) error {
	op := &handler.AddUserOperation{User: &protocol.User{
		Level:   0,
		Email:   email,
		Account: serial.ToTypedMessage(&vless.Account{Id: uuid, Flow: flow, Encryption: "none"}),
	}}
	_, err := a.handler.AlterInbound(ctx, &handler.AlterInboundRequest{Tag: tag, Operation: serial.ToTypedMessage(op)})
	if err != nil && strings.Contains(err.Error(), "already exists") {
		return nil
	}
	return err
}

// AddHysteriaUser adds a Hysteria2 user (auth = password) without restarting Xray.
func (a *API) AddHysteriaUser(ctx context.Context, tag, email, auth string) error {
	op := &handler.AddUserOperation{User: &protocol.User{
		Level:   0,
		Email:   email,
		Account: serial.ToTypedMessage(&hyaccount.Account{Auth: auth}),
	}}
	_, err := a.handler.AlterInbound(ctx, &handler.AlterInboundRequest{Tag: tag, Operation: serial.ToTypedMessage(op)})
	if err != nil && strings.Contains(err.Error(), "already exists") {
		return nil
	}
	return err
}

// RemoveUser removes a user from an inbound. Removing a missing user is treated as success.
func (a *API) RemoveUser(ctx context.Context, tag, email string) error {
	op := &handler.RemoveUserOperation{Email: email}
	_, err := a.handler.AlterInbound(ctx, &handler.AlterInboundRequest{Tag: tag, Operation: serial.ToTypedMessage(op)})
	if err != nil && (strings.Contains(err.Error(), "not found") || status.Code(err) == codes.NotFound) {
		return nil
	}
	return err
}

// InboundUsers lists the emails currently configured on an inbound.
func (a *API) InboundUsers(ctx context.Context, tag string) ([]string, error) {
	resp, err := a.handler.GetInboundUsers(ctx, &handler.GetInboundUserRequest{Tag: tag})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(resp.Users))
	for _, u := range resp.Users {
		out = append(out, u.Email)
	}
	return out, nil
}

// AddLoopbackSocksInbound attaches a temporary 127.0.0.1 SOCKS5 inbound via HandlerService.
func (a *API) AddLoopbackSocksInbound(ctx context.Context, tag string, port uint32) error {
	_, err := a.handler.AddInbound(ctx, &handler.AddInboundRequest{
		Inbound: &core.InboundHandlerConfig{
			Tag: tag,
			ReceiverSettings: serial.ToTypedMessage(&proxyman.ReceiverConfig{
				Listen: xnet.NewIPOrDomain(xnet.LocalHostIP),
				PortList: &xnet.PortList{
					Range: []*xnet.PortRange{xnet.SinglePortRange(xnet.Port(port))},
				},
			}),
			ProxySettings: serial.ToTypedMessage(&socks.ServerConfig{
				AuthType:   socks.AuthType_NO_AUTH,
				UdpEnabled: false,
			}),
		},
	})
	return err
}

// RemoveInbound detaches a dynamically added inbound. Removing a missing tag is treated as success.
func (a *API) RemoveInbound(ctx context.Context, tag string) error {
	_, err := a.handler.RemoveInbound(ctx, &handler.RemoveInboundRequest{Tag: tag})
	if err != nil && (strings.Contains(err.Error(), "not found") || status.Code(err) == codes.NotFound) {
		return nil
	}
	return err
}

// Stat is one counter, e.g. user>>>7>>>traffic>>>uplink.
type Stat struct {
	Name  string
	Value int64
}

// QueryStats returns counters matching pattern; with reset they are zeroed atomically.
func (a *API) QueryStats(ctx context.Context, pattern string, reset bool) ([]Stat, error) {
	// Xray's substring filter has no pagination. Allow the same bounded message
	// size as the agent-panel protocol for large read-only queries.
	var opts []grpc.CallOption
	if !reset {
		opts = append(opts, grpc.MaxCallRecvMsgSize(64<<20))
	}
	resp, err := a.stats.QueryStats(ctx, &stats.QueryStatsRequest{Pattern: pattern, Reset_: reset}, opts...)
	if err != nil {
		return nil, err
	}
	out := make([]Stat, 0, len(resp.Stat))
	for _, s := range resp.Stat {
		out = append(out, Stat{Name: s.Name, Value: s.Value})
	}
	return out, nil
}

// UserTraffic is a per-user traffic delta parsed from stats.
type UserTraffic struct {
	Email    string
	Uplink   int64
	Downlink int64
}

// UserTrafficDeltas reads and resets per-user traffic counters.
func (a *API) UserTrafficDeltas(ctx context.Context) ([]UserTraffic, error) {
	st, err := a.QueryStats(ctx, "user>>>", true)
	if err != nil {
		return nil, err
	}
	by := map[string]*UserTraffic{}
	var order []string
	for _, s := range st {
		parts := strings.Split(s.Name, ">>>")
		if len(parts) != 4 || parts[0] != "user" || parts[2] != "traffic" {
			continue
		}
		u, ok := by[parts[1]]
		if !ok {
			u = &UserTraffic{Email: parts[1]}
			by[parts[1]] = u
			order = append(order, parts[1])
		}
		switch parts[3] {
		case "uplink":
			u.Uplink += s.Value
		case "downlink":
			u.Downlink += s.Value
		}
	}
	out := make([]UserTraffic, 0, len(order))
	for _, e := range order {
		if u := by[e]; u.Uplink != 0 || u.Downlink != 0 {
			out = append(out, *u)
		}
	}
	return out, nil
}

// OnlineUser is a user with live connections and the number of distinct IPs.
type OnlineUser struct {
	Email  string
	IPs    int
	IPList []string // the addresses themselves (they also let the firewall trust VPN users)
}

// onlineWorkers is how many address lists are asked for at once: Xray has no call for all of
// them, and one call per online user in a row took ~0.2 ms each (seconds with many users).
const onlineWorkers = 16

// OnlineUsers lists users with live connections (needs policy statsUserOnline).
func (a *API) OnlineUsers(ctx context.Context) ([]OnlineUser, error) {
	resp, err := a.stats.GetAllOnlineUsers(ctx, &stats.GetAllOnlineUsersRequest{})
	if err != nil {
		return nil, err
	}
	out := make([]OnlineUser, len(resp.Users))
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(onlineWorkers, len(out)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				email := resp.Users[i]
				if parts := strings.Split(email, ">>>"); len(parts) >= 2 && parts[0] == "user" {
					email = parts[1]
				}
				ou := OnlineUser{Email: email}
				if ips, err := a.stats.GetStatsOnlineIpList(ctx, &stats.GetStatsRequest{Name: "user>>>" + email + ">>>online"}); err == nil {
					ou.IPs = len(ips.Ips)
					for ip := range ips.Ips {
						ou.IPList = append(ou.IPList, ip)
					}
				}
				out[i] = ou
			}
		}()
	}
	for i := range out {
		next <- i
	}
	close(next)
	wg.Wait()
	return out, nil
}

// InboundTrafficDeltas reads and resets the sum of all inbound counters.
func (a *API) InboundTrafficDeltas(ctx context.Context) (up, down int64, err error) {
	st, err := a.QueryStats(ctx, "inbound>>>", true)
	if err != nil {
		return 0, 0, err
	}
	for _, s := range st {
		switch {
		case strings.HasSuffix(s.Name, ">>>traffic>>>uplink"):
			up += s.Value
		case strings.HasSuffix(s.Name, ">>>traffic>>>downlink"):
			down += s.Value
		}
	}
	return up, down, nil
}
