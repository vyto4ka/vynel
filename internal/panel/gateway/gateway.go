// Package gateway is the panel's gRPC endpoint for nodes: Join (install token -> certificate)
// and Connect (mTLS session handed to the reconciler).
package gateway

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	"github.com/vyto4ka/vynel/internal/panel/ca"
	"github.com/vyto4ka/vynel/internal/panel/reconciler"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	nodev1 "github.com/vyto4ka/vynel/internal/proto/vynel/node/v1"
)

const (
	maxGatewayConns   = 256
	joinFailLimit     = 8
	joinFailWindow    = 5 * time.Minute
	joinBlockFor      = 15 * time.Minute
	maxTrackedJoinIPs = 4096
)

// Server implements NodeGateway.
type Server struct {
	nodev1.UnimplementedNodeGatewayServer
	svc       *service.Service
	ca        *ca.CA
	rec       *reconciler.Reconciler
	sni       string
	log       *slog.Logger
	joinGuard *joinGuard
	Ready     func()
}

// New creates the gateway.
func New(svc *service.Service, authority *ca.CA, rec *reconciler.Reconciler, sni string, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{svc: svc, ca: authority, rec: rec, sni: sni, log: log, joinGuard: newJoinGuard()}
}

// TLSConfig requires the exact SNI (anything else aborts the handshake before a certificate is
// sent) and verifies client certificates when present (Join has none, Connect requires one).
func (g *Server) TLSConfig() (*tls.Config, error) {
	cert, err := g.ca.ServerCert(g.sni)
	if err != nil {
		return nil, err
	}
	base := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    g.ca.Pool(),
		NextProtos:   []string{"h2"},
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if subtle.ConstantTimeCompare([]byte(hello.ServerName), []byte(g.sni)) != 1 {
				return nil, errors.New("unknown server name")
			}
			return base, nil
		},
	}, nil
}

// Serve listens on addr until ctx ends.
func (g *Server) Serve(ctx context.Context, addr string) error {
	tlsCfg, err := g.TLSConfig()
	if err != nil {
		return err
	}
	rawLis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	lis := newLimitListener(rawLis, maxGatewayConns)
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.ConnectionTimeout(10*time.Second),
		grpc.MaxConcurrentStreams(16),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (_ any, err error) {
			defer func() {
				if p := recover(); p != nil {
					g.log.Error("gateway unary panic", "method", info.FullMethod, "panic", p)
					err = status.Error(codes.Internal, "internal error")
				}
			}()
			return handler(ctx, req)
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
			defer func() {
				if p := recover(); p != nil {
					g.log.Error("gateway stream panic", "method", info.FullMethod, "panic", p)
					err = status.Error(codes.Internal, "internal error")
				}
			}()
			return handler(srv, ss)
		}),
		grpc.InTapHandle(func(ctx context.Context, info *tap.Info) (context.Context, error) {
			if info.FullMethodName == nodev1.NodeGateway_Join_FullMethodName {
				return ctx, nil
			}
			p, ok := peer.FromContext(ctx)
			if !ok {
				return nil, status.Error(codes.Unauthenticated, "no peer")
			}
			tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
			if !ok || len(tlsInfo.State.VerifiedChains) == 0 {
				return nil, status.Error(codes.Unauthenticated, "client certificate required")
			}
			return ctx, nil
		}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
		// Above gRPC's default 4 MB (large stats batches, whole snapshots for older agents).
		grpc.MaxRecvMsgSize(nodev1.MaxMessage), grpc.MaxSendMsgSize(nodev1.MaxMessage),
	)
	nodev1.RegisterNodeGatewayServer(srv, g)
	go func() {
		<-ctx.Done()
		srv.Stop()
	}()
	if g.Ready != nil {
		g.Ready()
	}
	g.log.Info("node gateway listening", "addr", lis.Addr().String(), "sni", g.sni)
	if err := srv.Serve(lis); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// Join registers a node with a one-time install token.
func (g *Server) Join(ctx context.Context, req *nodev1.JoinRequest) (*nodev1.JoinResponse, error) {
	if err := store.CheckWrites(ctx, g.svc.Store().DB); err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	ip := peerIP(ctx)
	if g.joinGuard != nil && ip != "" && g.joinGuard.blocked(ip) {
		g.log.Warn("node join rate-limited", "peer", peerAddr(ctx))
		return nil, status.Error(codes.ResourceExhausted, "too many failed join attempts")
	}
	var certDER []byte
	node, err := g.svc.ConsumeInstallToken(ctx, req.Token, func(n *store.Node) (string, error) {
		der, serial, err := g.ca.SignNode(req.CsrDer, n.ID)
		certDER = der
		return serial, err
	})
	if err != nil {
		if errors.Is(err, store.ErrWritesPaused) {
			return nil, status.Error(codes.Unavailable, err.Error())
		}
		if errors.Is(err, service.ErrInvalid) {
			if g.joinGuard != nil && ip != "" {
				g.joinGuard.fail(ip)
			}
			g.log.Warn("node join rejected", "peer", peerAddr(ctx), "err", err)
			return nil, status.Error(codes.PermissionDenied, err.Error())
		}
		return nil, status.Error(codes.Internal, err.Error())
	}
	if g.joinGuard != nil && ip != "" {
		g.joinGuard.ok(ip)
	}
	if err := g.svc.LearnNodeCountry(ctx, node.ID, req.Country); err != nil {
		g.log.Warn("node country", "node", node.Code, "err", err)
	} else if n, err := g.svc.Node(ctx, node.ID); err == nil {
		node = n
	}
	g.notePeer(ctx, node.ID)
	g.log.Info("node joined", "node", node.Code, "country", node.Country, "peer", peerAddr(ctx))
	return &nodev1.JoinResponse{CertDer: certDER, CaDer: g.ca.Cert.Raw, NodeId: node.ID, NodeCode: node.Code}, nil
}

// Connect authenticates the node by its client certificate and hands the stream to the reconciler.
func (g *Server) Connect(stream grpc.BidiStreamingServer[nodev1.NodeMessage, nodev1.PanelMessage]) error {
	if _, _, phase, err := store.Handoff(stream.Context(), g.svc.Store().DB); err != nil || phase == "standby" {
		return status.Error(codes.Unavailable, "panel awaiting migration")
	}
	node, err := g.authenticate(stream.Context())
	if err != nil {
		return err
	}
	if !node.Enabled {
		g.log.Info("disabled node connected; it will receive an empty config", "node", node.Code)
	}
	g.notePeer(stream.Context(), node.ID)
	return g.rec.Serve(node.ID, stream)
}

// FetchGeoAsset streams a panel-managed .dat file to an authenticated node in 256 KiB chunks.
func (g *Server) FetchGeoAsset(req *nodev1.FetchGeoAssetRequest, stream grpc.ServerStreamingServer[nodev1.GeoAssetChunk]) error {
	if _, err := g.authenticate(stream.Context()); err != nil {
		return err
	}
	rc, _, err := g.svc.OpenGeoAsset(stream.Context(), req.Name, req.Sha256)
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return status.Error(codes.NotFound, "geo asset not found")
		}
		return status.Error(codes.Internal, err.Error())
	}
	defer rc.Close()

	buf := make([]byte, 256*1024)
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			if err := stream.Send(&nodev1.GeoAssetChunk{Data: buf[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return status.Error(codes.Internal, rerr.Error())
		}
	}
}

func (g *Server) authenticate(ctx context.Context) (*store.Node, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 {
		return nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	serial := ca.SerialHex(info.State.VerifiedChains[0][0].SerialNumber)
	node, err := g.svc.NodeByCertSerial(ctx, serial)
	if errors.Is(err, service.ErrNotFound) {
		g.log.Warn("connection with a revoked or unknown certificate", "peer", p.Addr.String(), "serial", serial)
		return nil, status.Error(codes.PermissionDenied, "certificate revoked")
	} else if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return node, nil
}

// notePeer remembers the address a node connects from: the firewall opens the gateway port
// to these addresses only.
func (g *Server) notePeer(ctx context.Context, nodeID int64) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return
	}
	host, _, err := net.SplitHostPort(p.Addr.String())
	if err != nil {
		return
	}
	if err := g.svc.RecordNodePeerIP(ctx, nodeID, host); err != nil {
		g.log.Warn("cannot store the node's address", "node", nodeID, "err", err)
	}
}

func peerIP(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(p.Addr.String())
	if err != nil {
		return ""
	}
	return host
}

func peerAddr(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok {
		return p.Addr.String()
	}
	return "?"
}

// String helps debugging.
func (g *Server) String() string { return fmt.Sprintf("gateway(%s)", g.sni) }

// joinGuard throttles repeated failed Join RPCs per source IP while an install token is pending.
type joinGuard struct {
	mu        sync.Mutex
	m         map[string]*joinFails
	lastPrune time.Time
	now       func() time.Time
}

type joinFails struct {
	n     int
	since time.Time
	until time.Time
}

func newJoinGuard() *joinGuard {
	return &joinGuard{m: map[string]*joinFails{}, now: time.Now}
}

func (jg *joinGuard) blocked(ip string) bool {
	jg.mu.Lock()
	defer jg.mu.Unlock()
	now := jg.now()
	if f := jg.m[ip]; f != nil {
		return now.Before(f.until)
	}
	if len(jg.m) >= maxTrackedJoinIPs {
		for _, f := range jg.m {
			if !now.Before(f.until) {
				return false
			}
		}
		return true
	}
	return false
}

func (jg *joinGuard) fail(ip string) {
	jg.mu.Lock()
	defer jg.mu.Unlock()
	now := jg.now()
	if len(jg.m) > maxTrackedJoinIPs/2 && (len(jg.m) >= maxTrackedJoinIPs || now.Sub(jg.lastPrune) >= time.Minute) {
		jg.lastPrune = now
		for k, f := range jg.m {
			if !now.Before(f.until) && now.Sub(f.since) > joinFailWindow {
				delete(jg.m, k)
			}
		}
	}
	f := jg.m[ip]
	if f == nil {
		if len(jg.m) >= maxTrackedJoinIPs {
			for k, old := range jg.m {
				if !now.Before(old.until) {
					delete(jg.m, k)
					break
				}
			}
			if len(jg.m) >= maxTrackedJoinIPs {
				return
			}
		}
		f = &joinFails{since: now}
		jg.m[ip] = f
	} else if now.Sub(f.since) > joinFailWindow {
		f.n, f.since = 0, now
	}
	if f.n++; f.n >= joinFailLimit {
		f.until, f.n = now.Add(joinBlockFor), 0
	}
}

func (jg *joinGuard) ok(ip string) {
	jg.mu.Lock()
	delete(jg.m, ip)
	jg.mu.Unlock()
}

// limitListener bounds concurrent accepted TCP connections on the gateway listener so a flood
// of stalled handshakes cannot exhaust file descriptors or goroutines.
type limitListener struct {
	net.Listener
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newLimitListener(l net.Listener, limit int) net.Listener {
	return &limitListener{Listener: l, sem: make(chan struct{}, limit), done: make(chan struct{})}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case l.sem <- struct{}{}:
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.sem }}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
