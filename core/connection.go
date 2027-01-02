package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

var ErrRevoked = errors.New("device credential revoked")
var ErrSuperseded = errors.New("another Plori Desktop is connected as this device")

// ErrUpgradeRequired is returned, wrapped with the server's reason naming the minimum
// version, when the control plane refuses this version.
var ErrUpgradeRequired = errors.New("update required")

type Core struct {
	Store            CredentialStore
	BaseURL, Version string
	Client           string // devicewire client name; selects the minimum version the control plane applies
	HTTPClient       *http.Client
	Echo             bool
	OnEvent          func(string)
	Wait             func(context.Context, time.Duration) error
	mu               sync.Mutex
	settings         Settings
	servers          map[devicewire.Server]*mcp.Server
	files            FileHost
	leases           Leases
	changed          chan struct{}
	sessions         map[sessionKey]*rpcSession
	stopped          map[sessionKey]bool
	releasing        map[string]chan struct{}
	ended            map[devicewire.Server]chan struct{}
}

// RunScope describes the run that a device MCP session serves. A server reads it from the
// context of a tool call with RunScopeFrom.
type RunScope struct {
	RunID string
	// ThreadID is the conversation of the run, from the run's first request frame. It is empty
	// for a run without a thread and from a control plane that does not send it.
	ThreadID      string
	FolderGrantID string
	AgentPage     string
	// Local is true for a call from an agent on this computer, and false for a call from the relay.
	Local bool
	// Ended is closed when the device ends agent work on the server: Stop, the server
	// switched off, sign-out, revocation or the end of Run (relay only). State a server keeps across runs,
	// such as a conversation's browser page, ends with it.
	Ended <-chan struct{}
}

type runScopeKey struct{}

// WithRunScope returns ctx carrying scope.
func WithRunScope(ctx context.Context, scope RunScope) context.Context {
	return context.WithValue(ctx, runScopeKey{}, scope)
}

// RunScopeFrom returns the run scope carried by ctx.
func RunScopeFrom(ctx context.Context) (RunScope, bool) {
	scope, ok := ctx.Value(runScopeKey{}).(RunScope)
	return scope, ok
}

// endedLocked returns the channel that closes when agent work on server ends. Called with c.mu held.
func (c *Core) endedLocked(server devicewire.Server) chan struct{} {
	if c.ended == nil {
		c.ended = make(map[devicewire.Server]chan struct{})
	}
	ch := c.ended[server]
	if ch == nil {
		ch = make(chan struct{})
		c.ended[server] = ch
	}
	return ch
}

// endLocked closes the ended channel of server, or of every server when all is true. Called
// with c.mu held.
func (c *Core) endLocked(server devicewire.Server, all bool) {
	for name, ch := range c.ended {
		if all || name == server {
			close(ch)
			delete(c.ended, name)
		}
	}
}

func (c *Core) Register(name devicewire.Server, server *mcp.Server) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.servers == nil {
		c.servers = make(map[devicewire.Server]*mcp.Server)
	}
	c.servers[name] = server
}
func (c *Core) SetSettings(s Settings) {
	var drains sessionDrains
	c.mu.Lock()
	for key := range c.sessions {
		if c.settings.Enabled(key.server) && !s.Enabled(key.server) {
			drains = append(drains, c.stopSession(key))
		}
	}
	for name := range c.ended {
		if c.settings.Enabled(name) && !s.Enabled(name) {
			c.endLocked(name, false)
		}
	}
	c.settings = s
	c.changedLocked()
	c.mu.Unlock()
	drains.wait()
}

func (c *Core) changedLocked() {
	if c.changed != nil {
		select {
		case c.changed <- struct{}{}:
		default:
		}
	}
}

// StopServer stops every run on the server and ends the state the server keeps across runs.
func (c *Core) StopServer(name devicewire.Server) {
	var drains sessionDrains
	c.mu.Lock()
	for key := range c.sessions {
		if key.server == name {
			drains = append(drains, c.stopSession(key))
		}
	}
	c.endLocked(name, false)
	c.mu.Unlock()
	drains.wait()
}

func (c *Core) stopSession(key sessionKey) <-chan struct{} {
	c.stopped[key] = true
	c.sessions[key].stopped.Store(true)
	return c.closeSession(key)
}

func (c *Core) hello(id string) devicewire.Frame {
	c.mu.Lock()
	defer c.mu.Unlock()
	servers := []devicewire.Server{}
	for _, n := range []devicewire.Server{devicewire.ServerBrowser, devicewire.ServerAndroid, devicewire.ServerFiles, devicewire.ServerEcho} {
		if c.enabledServer(n) != nil {
			servers = append(servers, n)
		}
	}
	return devicewire.Frame{Type: devicewire.FrameHello, Hello: &devicewire.Hello{
		DeviceID:          id,
		Client:            c.Client,
		AppVersion:        c.Version,
		Platform:          runtime.GOOS,
		Servers:           servers,
		BrowserEnableCard: c.files == nil || c.servers[devicewire.ServerBrowser] != nil,
	}}
}
func (c *Core) event(s string) {
	if c.OnEvent != nil {
		c.OnEvent(s)
	}
}
func waitDuration(ctx context.Context, duration time.Duration) error { return wait(ctx, duration) }

func (c *Core) Run(ctx context.Context) error {
	if err := validateBaseURL(c.BaseURL); err != nil {
		return err
	}
	cred, err := c.Store.Load()
	if err != nil {
		return err
	}
	if strings.TrimRight(c.BaseURL, "/") != cred.BaseURL {
		return errors.New("device credential belongs to a different base URL")
	}
	if c.Echo {
		c.Register(devicewire.ServerEcho, echoServer())
	}
	c.mu.Lock()
	c.changed = make(chan struct{}, 1)
	c.mu.Unlock()
	defer c.endRelay()
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return errors.New("invalid base URL scheme")
	}
	u.Path = strings.TrimRight(u.Path, "/") + devicewire.ConnectPath
	delay := time.Second
	for ctx.Err() == nil {
		h := http.Header{}
		h.Set("Authorization", "Bearer "+cred.Secret)
		conn, resp, e := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPHeader: h, HTTPClient: secureClient(c.HTTPClient)})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if e != nil {
			if resp != nil && resp.StatusCode == http.StatusUnauthorized {
				return c.rejectCredential()
			}
			if ctx.Err() == nil {
				c.event("offline")
			}
		} else {
			c.event("connected")
			delay = time.Second
			e = c.serve(ctx, conn, cred.DeviceID)
			_ = conn.CloseNow()
			c.event("disconnected")
			if websocket.CloseStatus(e) == devicewire.CloseSuperseded {
				return ErrSuperseded
			}
			var closed websocket.CloseError
			if errors.As(e, &closed) && closed.Code == websocket.StatusPolicyViolation && closed.Reason == "the device is revoked" {
				return c.rejectCredential()
			}
			if closed.Code == devicewire.CloseUpgradeRequired {
				c.event("upgrade_required")
				return fmt.Errorf("%w: %s", ErrUpgradeRequired, closed.Reason)
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		wait := delay + time.Duration(rand.Int64N(int64(delay/2)+1)) //nolint:gosec // G404: backoff jitter timing, not security-relevant
		waitFor := c.Wait
		if waitFor == nil {
			waitFor = waitDuration
		}
		if err := waitFor(ctx, wait); err != nil {
			return nil
		}
		if delay < 30*time.Second {
			delay = min(delay*2, 30*time.Second)
		}
	}
	return nil
}

func (c *Core) rejectCredential() error {
	err := c.Store.Delete()
	c.rejectFiles()
	if err != nil {
		return fmt.Errorf("delete revoked credential: %w", err)
	}
	c.event("revoked")
	return ErrRevoked
}

type sessionKey struct {
	run       string
	server    devicewire.Server
	local     bool
	agentPage bool
	remote    bool
}
type rpcSession struct {
	scope      RunScope
	stopped    atomic.Bool
	conn       mcp.Connection
	server     *mcp.ServerSession
	mu         sync.Mutex
	pending    map[any]chan []byte
	closed     chan struct{}
	turn       chan struct{}
	sequence   int64
	initResult []byte
	timer      *time.Timer
	generation uint64
	ended      chan struct{}
	release    func()
	closing    chan struct{}
	hookDone   chan struct{}
}

type leaseKey struct{}

// A session can hold one server-managed lease at a time.
func OnLeaseRelease(ctx context.Context, release func()) {
	if r, ok := ctx.Value(leaseKey{}).(*rpcSession); ok {
		r.mu.Lock()
		r.release = release
		r.mu.Unlock()
	}
}

func (r *rpcSession) releaseLease() {
	r.mu.Lock()
	release := r.release
	r.release = nil
	r.mu.Unlock()
	if release != nil {
		release()
	}
}

func newSession(ctx context.Context, s *mcp.Server) (*rpcSession, error) {
	a, b := mcp.NewInMemoryTransports()
	r := &rpcSession{pending: make(map[any]chan []byte), closed: make(chan struct{}), turn: make(chan struct{})}
	close(r.turn)
	ss, err := s.Connect(context.WithValue(ctx, leaseKey{}, r), b, nil)
	if err != nil {
		return nil, err
	}
	conn, err := a.Connect(ctx)
	if err != nil {
		_ = ss.Close()
		return nil, err
	}
	r.conn, r.server = conn, ss
	go r.read(ctx)
	return r, nil
}
func (r *rpcSession) read(ctx context.Context) {
	defer close(r.closed)
	for {
		msg, err := r.conn.Read(ctx)
		if err != nil {
			return
		}
		response, ok := msg.(*jsonrpc.Response)
		if !ok {
			continue
		}
		data, err := jsonrpc.EncodeMessage(msg)
		if err != nil {
			continue
		}
		r.mu.Lock()
		ch := r.pending[response.ID.Raw()]
		delete(r.pending, response.ID.Raw())
		r.mu.Unlock()
		if ch != nil {
			ch <- data
		}
	}
}
func (r *rpcSession) request(ctx context.Context, payload []byte) ([]byte, error) {
	msg, err := jsonrpc.DecodeMessage(payload)
	if err != nil {
		return nil, err
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok {
		return nil, errors.New("expected JSON-RPC request")
	}
	originalID := req.ID
	if originalID.IsValid() {
		r.sequence++
		req.ID, err = jsonrpc.MakeID(float64(r.sequence))
		if err != nil {
			return nil, err
		}
	}
	var ch chan []byte
	if req.ID.IsValid() {
		ch = make(chan []byte, 1)
		r.mu.Lock()
		r.pending[req.ID.Raw()] = ch
		r.mu.Unlock()
		defer func() { r.mu.Lock(); delete(r.pending, req.ID.Raw()); r.mu.Unlock() }()
	}
	if err = r.conn.Write(ctx, req); err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, nil
	}
	select {
	case data := <-ch:
		msg, err := jsonrpc.DecodeMessage(data)
		if err != nil {
			return nil, err
		}
		response, ok := msg.(*jsonrpc.Response)
		if !ok {
			return nil, errors.New("expected JSON-RPC response")
		}
		response.ID = originalID
		return jsonrpc.EncodeMessage(response)
	case <-r.closed:
		return nil, mcp.ErrConnectionClosed
	case <-ctx.Done():
		notification, _ := jsonrpc.DecodeMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d}}`, r.sequence)))
		cancelCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = r.conn.Write(cancelCtx, notification)
		return nil, ctx.Err()
	}
}

func (r *rpcSession) dispatch(ctx, sessionCtx context.Context, payload []byte) ([]byte, error) {
	msg, err := jsonrpc.DecodeMessage(payload)
	if err != nil {
		return nil, err
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok {
		return nil, errors.New("expected JSON-RPC request")
	}
	if r.initResult == nil {
		init := payload
		if req.Method != "initialize" {
			init = []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"plori-desktop","version":"1"}}}`)
		}
		result, err := r.request(sessionCtx, init)
		if err != nil {
			return nil, err
		}
		parsed, err := jsonrpc.DecodeMessage(result)
		if err != nil {
			return nil, err
		}
		response, ok := parsed.(*jsonrpc.Response)
		if !ok || response.Error != nil {
			return result, nil
		}
		_, err = r.request(sessionCtx, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
		if err != nil {
			return nil, err
		}
		r.initResult = result
		if req.Method == "initialize" {
			return result, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.Method == "initialize" {
		parsed, err := jsonrpc.DecodeMessage(r.initResult)
		if err != nil {
			return nil, err
		}
		response := parsed.(*jsonrpc.Response)
		response.ID = req.ID
		return jsonrpc.EncodeMessage(response)
	}
	if req.Method == "notifications/initialized" {
		return nil, nil
	}
	return r.request(ctx, payload)
}

func (c *Core) endRelay() {
	var drains sessionDrains
	c.mu.Lock()
	for key := range c.sessions {
		if !key.local {
			drains = append(drains, c.closeSession(key))
		}
	}
	for key := range c.stopped {
		if !key.local {
			delete(c.stopped, key)
		}
	}
	c.endLocked("", true)
	c.changed = nil
	c.mu.Unlock()
	drains.wait()
}

type sessionDrains []<-chan struct{}

func (drains sessionDrains) wait() {
	if len(drains) == 0 {
		return
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for _, done := range drains {
		select {
		case <-done:
		case <-timer.C:
			return
		}
	}
}

// The session fences its target until both SDK handlers and lease callbacks have returned.
func (c *Core) closeSession(key sessionKey) <-chan struct{} {
	session := c.sessions[key]
	if session.closing != nil {
		return session.closing
	}
	session.closing = make(chan struct{})
	if session.timer != nil {
		session.timer.Stop()
	}
	if session.ended != nil {
		close(session.ended)
	}
	hook := session.hookDone
	go func() {
		_ = session.conn.Close()
		_ = session.server.Close()
		if hook != nil {
			<-hook
		}
		session.releaseLease()
		c.mu.Lock()
		delete(c.sessions, key)
		c.releaseTarget(key)
		close(session.closing)
		c.mu.Unlock()
	}()
	return session.closing
}

func (c *Core) touchSession(key sessionKey, session *rpcSession) {
	session.generation++
	generation := session.generation
	if session.timer != nil {
		session.timer.Stop()
	}
	session.timer = time.AfterFunc(devicewire.LeaseIdle, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.sessions[key] != session || session.generation != generation {
			return
		}
		c.closeSession(key)
	})
}

type deviceConnection struct {
	core        *Core
	ctx, parent context.Context
	conn        *websocket.Conn
}

func (d *deviceConnection) write(f devicewire.Frame) error {
	if len(f.Payload) > devicewire.MaxPayloadBytes {
		return errors.New("response exceeds payload limit")
	}
	// coder/websocket serializes complete writes and honors the caller's deadline
	// while waiting for its writer. A stalled peer must not also block heartbeats.
	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()
	return wsjson.Write(ctx, d.conn, f)
}

func (c *Core) serve(parent context.Context, conn *websocket.Conn, id string) error {
	ctx, cancel := context.WithCancel(parent)
	defer c.disconnectFiles()
	defer cancel()
	conn.SetReadLimit(devicewire.MaxPayloadBytes + 65536)
	d := &deviceConnection{core: c, ctx: ctx, parent: parent, conn: conn}
	if err := d.write(c.hello(id)); err != nil {
		return err
	}
	changed := c.changed
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				if d.write(c.hello(id)) != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		var frame devicewire.Frame
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			return err
		}
		if err := frame.Validate(); err != nil {
			return err
		}
		if err := d.handle(frame); err != nil {
			return err
		}
	}
}

func (d *deviceConnection) handle(f devicewire.Frame) error {
	switch f.Type {
	case devicewire.FrameStopJobs:
		d.core.mu.Lock()
		host := d.core.files
		d.core.mu.Unlock()
		if host != nil {
			ids := host.StopJobs(f.FolderGrantID, f.JobIDs)
			if len(ids) > 0 {
				return d.write(devicewire.Frame{Type: devicewire.FrameJobsStopped, ID: f.ID, FolderGrantID: f.FolderGrantID, JobIDs: ids})
			}
		}
	case devicewire.FramePing:
		return d.write(devicewire.Frame{Type: devicewire.FramePong, ID: f.ID})
	case devicewire.FrameRelease:
		d.core.release(f.RunID, false)
	case devicewire.FrameRequest:
		return d.request(f)
	}
	return nil
}

func (c *Core) release(runID string, local bool) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if done := c.releasing[runID]; done != nil {
		return done
	}
	if c.releasing == nil {
		c.releasing = make(map[string]chan struct{})
	}
	done := make(chan struct{})
	c.releasing[runID] = done
	pending := 0
	finish := func() {
		if !local {
			for key := range c.stopped {
				if key.run == runID && !key.local {
					delete(c.stopped, key)
				}
			}
		}
		close(done)
		delete(c.releasing, runID)
	}
	for key, session := range c.sessions {
		if key.run != runID || key.local != local {
			continue
		}
		if local && session.closing == nil {
			c.touchSession(key, session)
		}
		pending++
		go func() {
			c.releaseSession(key, session)
			c.mu.Lock()
			pending--
			if pending == 0 {
				finish()
			}
			c.mu.Unlock()
		}()
	}
	if pending == 0 {
		finish()
	}
	return done
}

func (c *Core) releaseSession(key sessionKey, session *rpcSession) {
	<-session.turn
	c.mu.Lock()
	if c.sessions[key] != session {
		c.mu.Unlock()
		return
	}
	if !key.local || session.closing != nil {
		done := c.closeSession(key)
		c.mu.Unlock()
		<-done
		return
	}
	session.timer.Stop()
	session.generation++
	session.hookDone = make(chan struct{})
	c.mu.Unlock()
	session.releaseLease()
	c.mu.Lock()
	close(session.hookDone)
	session.hookDone = nil
	if session.closing == nil {
		c.releaseTarget(key)
	}
	c.mu.Unlock()
}

func (key sessionKey) exclusive() bool {
	// Phone drivers lease individual devices by serial.
	return !key.agentPage && key.server != devicewire.ServerAndroid && key.server != devicewire.ServerIOS
}

func (c *Core) releaseTarget(key sessionKey) {
	if key.exclusive() {
		c.leases.releaseTarget(key.server, key.run)
	}
}

func (c *Core) acquireLocked(key sessionKey) bool {
	if c.releasing[key.run] != nil {
		return false
	}
	if session := c.sessions[key]; session != nil && session.closing != nil {
		return false
	}
	if !key.exclusive() {
		return true
	}
	// Core's idle timer starts teardown. Only completed teardown permits takeover.
	return c.leases.acquire(key.server, key.run, true)
}

func (c *Core) enabledServer(server devicewire.Server) *mcp.Server {
	if server == devicewire.ServerFiles && c.files != nil || c.settings.Enabled(server) || (server == devicewire.ServerEcho && c.Echo) {
		return c.servers[server]
	}
	return nil
}

func (c *Core) requestSession(ctx context.Context, key sessionKey, threadID, grantID string) (*rpcSession, <-chan struct{}, chan struct{}, devicewire.ErrorCode, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, "", err
	}
	srv := c.enabledServer(key.server)
	// iOS is available only to agents running through the local Desktop grant.
	if srv == nil || c.stopped[key] || key.server == devicewire.ServerIOS && (!key.local || key.remote) {
		return nil, nil, nil, devicewire.ErrCapabilityOff, nil
	}
	session := c.sessions[key]
	if key.server == devicewire.ServerFiles && (key.local || threadID == "" || grantID == "" || session != nil && (session.scope.ThreadID != threadID || session.scope.FolderGrantID != grantID)) {
		return nil, nil, nil, devicewire.ErrCapabilityOff, nil
	}
	if !c.acquireLocked(key) {
		return nil, nil, nil, devicewire.ErrDeviceBusy, nil
	}
	if session == nil {
		var err error
		var ended chan struct{}
		scope := RunScope{RunID: key.run, ThreadID: threadID, FolderGrantID: grantID, Local: key.local && !key.remote}
		if key.agentPage {
			scope.AgentPage = key.run
		}
		if key.local {
			ctx = context.Background()
			ended = make(chan struct{})
			scope.Ended = ended
		} else {
			scope.Ended = c.endedLocked(key.server)
		}
		session, err = newSession(WithRunScope(ctx, scope), srv)
		if err != nil {
			c.releaseTarget(key)
			return nil, nil, nil, "", err
		}
		session.scope = scope
		if key.server == devicewire.ServerFiles {
			session.hookDone = make(chan struct{})
			go session.acquireFileLease(c.files)
		}
		session.ended = ended
		if c.sessions == nil {
			c.sessions = make(map[sessionKey]*rpcSession)
			c.stopped = make(map[sessionKey]bool)
		}
		c.sessions[key] = session
	}
	if !key.local {
		c.touchSession(key, session)
	}
	previous := session.turn
	next := make(chan struct{})
	session.turn = next
	return session, previous, next, "", nil
}

func (d *deviceConnection) request(f devicewire.Frame) error {
	rpcID, notification, err := devicewire.RequestID(f.Payload)
	if err != nil {
		return err
	}
	parent := d.parent
	if f.Server == devicewire.ServerFiles {
		if notification {
			return nil
		}
		parent = d.ctx
	}
	session, previous, next, failure, err := d.core.requestSession(parent, sessionKey{run: f.RunID, server: f.Server}, f.ThreadID, f.FolderGrantID)
	if err != nil {
		return err
	}
	if failure != "" {
		if notification {
			return nil
		}
		return d.write(devicewire.Frame{Type: devicewire.FrameResponse, ID: f.ID, Payload: devicewire.ErrorResponse(rpcID, failure, string(failure))})
	}
	go d.dispatch(f, rpcID, notification, session, previous, next)
	return nil
}

func (d *deviceConnection) dispatch(f devicewire.Frame, rpcID json.RawMessage, notification bool, session *rpcSession, previous <-chan struct{}, next chan struct{}) {
	defer close(next)
	<-previous
	if d.ctx.Err() != nil {
		return
	}
	if f.Server == devicewire.ServerFiles {
		select {
		case <-session.hookDone:
		case <-session.closed:
			_ = d.write(devicewire.Frame{Type: devicewire.FrameResponse, ID: f.ID, Payload: devicewire.ErrorResponse(rpcID, devicewire.ErrResultUnknown, string(devicewire.ErrResultUnknown))})
			return
		}
	}
	payload, err := session.dispatch(d.ctx, d.parent, f.Payload)
	if notification {
		return
	}
	if err != nil {
		payload = devicewire.ErrorResponse(rpcID, devicewire.ErrResultUnknown, string(devicewire.ErrResultUnknown))
	}
	if f.Server == devicewire.ServerAndroid && session.stopped.Load() {
		payload = devicewire.ErrorResponse(rpcID, devicewire.ErrCapabilityOff, string(devicewire.ErrCapabilityOff))
	}
	if len(payload) > devicewire.MaxPayloadBytes {
		payload = devicewire.ErrorResponse(rpcID, devicewire.ErrResultUnknown, "response exceeds payload limit")
	}
	_ = d.write(devicewire.Frame{Type: devicewire.FrameResponse, ID: f.ID, Payload: payload})
}
func echoServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, args struct {
		Text string `json:"text"`
	}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: args.Text}}}, nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "sleep"}, func(ctx context.Context, _ *mcp.CallToolRequest, args struct {
		MS int `json:"ms"`
	}) (*mcp.CallToolResult, any, error) {
		t := time.NewTimer(time.Duration(args.MS) * time.Millisecond)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-t.C:
			return &mcp.CallToolResult{}, nil, nil
		}
	})
	return s
}
