package electrum

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limit is how long anything that must not block may take. It is generous to suit slow machines.
const limit = 5 * time.Second

// fakeServer is the server side of a client's connection.
type fakeServer struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	mu   sync.Mutex
}

func (f *fakeServer) send(format string, args ...interface{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = fmt.Fprintf(f.conn, format+"\n", args...)
}

func (f *fakeServer) result(id uint64, result string) {
	f.send(`{"jsonrpc":"2.0","id":%d,"result":%s}`, id, result)
}

func (f *fakeServer) notify(scripthash, status string) {
	f.send(`{"jsonrpc":"2.0","method":"blockchain.scripthash.subscribe","params":[%q,%q]}`, scripthash, status)
}

// serve calls handle for every line from the client until the connection ends.
func (f *fakeServer) serve(handle func(line []byte)) {
	go func() {
		for {
			line, err := f.r.ReadBytes(nl)
			if err != nil {
				return
			}
			handle(line)
		}
	}()
}

// serveRequests is serve for requests that are not batches.
func (f *fakeServer) serveRequests(handle func(req request)) {
	f.serve(func(line []byte) {
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			f.t.Errorf("fake server got an invalid request: %v", err)
			return
		}
		handle(req)
	})
}

// connect returns a client that has completed the handshake with a fake server.
func connect(t *testing.T) (*Client, *fakeServer) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	accepted := make(chan *fakeServer, 1)
	go func() {
		defer close(accepted)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		f := &fakeServer{t: t, conn: conn, r: bufio.NewReader(conn)}
		line, err := f.r.ReadBytes(nl)
		if err != nil {
			return
		}
		var req request
		if json.Unmarshal(line, &req) == nil {
			f.result(req.ID, `["test-server","`+ProtocolVersion+`"]`)
		}
		accepted <- f
	}()

	client, err := NewClientTCP(testContext(t), ln.Addr().String())
	require.NoError(t, err)
	f := <-accepted
	require.NotNil(t, f)
	t.Cleanup(func() {
		client.Shutdown()
		f.conn.Close()
	})
	return client, f
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	return ctx
}

// within fails the test if fn does not return in time.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("%s did not return within %s", what, limit)
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v, ok := <-ch:
		require.True(t, ok, "channel is closed")
		return v
	case <-time.After(limit):
		t.Fatal("nothing received")
		panic("unreachable")
	}
}

func requireClosed[T any](t *testing.T, ch <-chan T) {
	t.Helper()
	timeout := time.After(limit)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("channel is not closed")
		}
	}
}

func TestNotificationBurstIsDeliveredInOrder(t *testing.T) {
	client, server := connect(t)
	const count = 2000
	server.serveRequests(func(req request) {
		// Notifications right behind the reply must not be missed or overtake it.
		server.result(req.ID, `"initial"`)
		for i := range count {
			server.notify("aa", fmt.Sprint(i))
		}
		server.result(req.ID+1, "null") // the ping below
	})

	sub, notifs := client.SubscribeScripthash()
	require.NoError(t, sub.Add(testContext(t), "aa"))
	// The reader is far behind, yet requests still work.
	require.NoError(t, client.Ping(testContext(t)))

	assert.Equal(t, [2]string{"aa", "initial"}, receive(t, notifs).Params)
	for i := range count {
		require.Equal(t, [2]string{"aa", fmt.Sprint(i)}, receive(t, notifs).Params)
	}
}

func TestSubscribeAfterShutdown(t *testing.T) {
	client, _ := connect(t)
	client.Shutdown()

	sub, notifs := client.SubscribeScripthash()
	requireClosed(t, notifs)
	assert.ErrorIs(t, sub.Add(context.Background(), "aa"), ErrServerShutdown)
	_, err := client.SubscribeHeaders(context.Background())
	assert.ErrorIs(t, err, ErrServerShutdown)
	_, err = client.SubscribeMasternode(context.Background(), "aa")
	assert.ErrorIs(t, err, ErrServerShutdown)
}

func TestDisconnectClosesSubscriptions(t *testing.T) {
	client, server := connect(t)
	server.serveRequests(func(req request) {
		if req.Method == "blockchain.headers.subscribe" {
			server.result(req.ID, `{"height":1,"hex":"00"}`)
		} else {
			server.result(req.ID, `"status"`)
		}
	})

	headers, err := client.SubscribeHeaders(testContext(t))
	require.NoError(t, err)
	assert.EqualValues(t, 1, receive(t, headers).Height)
	server.send(`{"method":"blockchain.headers.subscribe","params":[{"height":2,"hex":"00"}]}`)
	assert.EqualValues(t, 2, receive(t, headers).Height)
	masternode, err := client.SubscribeMasternode(testContext(t), "aa")
	require.NoError(t, err)
	assert.Equal(t, "status", receive(t, masternode))
	_, notifs := client.SubscribeScripthash()

	server.conn.Close()
	requireClosed(t, headers)
	requireClosed(t, masternode)
	requireClosed(t, notifs)
	assert.ErrorIs(t, receive(t, client.Error), io.EOF)
}

func TestReconnectsDoNotLeakGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	for range 20 {
		client, server := connect(t)
		server.serveRequests(func(req request) {
			server.result(req.ID, `"status"`)
			server.notify("aa", "unread 1")
			server.notify("aa", "unread 2")
		})
		sub, _ := client.SubscribeScripthash()
		require.NoError(t, sub.Add(testContext(t), "aa"))
		client.Shutdown()
		server.conn.Close()
	}
	// Polled by hand: assert.Eventually runs goroutines of its own.
	deadline := time.Now().Add(limit)
	for runtime.NumGoroutine() > before+5 {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines before, %d after", before, runtime.NumGoroutine())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPendingRequestsFailOnDisconnect(t *testing.T) {
	client, server := connect(t)
	received := make(chan struct{}, 2)
	server.serve(func([]byte) { received <- struct{}{} })

	errs := make(chan error, 2)
	go func() { errs <- client.Ping(context.Background()) }()
	go func() {
		_, err := client.ListUnspentBatch(context.Background(), []string{"aa"})
		errs <- err
	}()
	receive(t, received)
	receive(t, received)
	server.conn.Close()

	assert.ErrorIs(t, receive(t, errs), ErrServerShutdown)
	assert.ErrorIs(t, receive(t, errs), ErrServerShutdown)
}

func TestInstantRepliesAreNotLost(t *testing.T) {
	client, server := connect(t)
	server.serveRequests(func(req request) { server.result(req.ID, "null") })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 1000 {
				if err := client.Ping(ctx); err != nil {
					t.Errorf("ping: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	assert.Empty(t, client.handlers)
}

func TestLateAndDuplicateRepliesAreIgnored(t *testing.T) {
	client, server := connect(t)
	requests := make(chan request, 10)
	server.serveRequests(func(req request) { requests <- req })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	sub, notifs := client.SubscribeScripthash()
	require.ErrorIs(t, sub.Add(ctx, "aa"), ErrTimeout)
	late := receive(t, requests)
	server.result(late.ID, `"late"`)
	server.result(late.ID, `"late"`)
	server.send("not JSON")

	done := make(chan error, 1)
	go func() { done <- client.Ping(testContext(t)) }()
	server.result(receive(t, requests).ID, "null")
	require.NoError(t, receive(t, done))
	select {
	case n := <-notifs:
		t.Fatalf("got a notification for a failed Add: %v", n)
	default:
	}
}

func TestRemoveAndAddDoNotBlockOnUnreadNotifications(t *testing.T) {
	client, server := connect(t)
	server.serveRequests(func(req request) {
		if req.Method == "server.ping" {
			server.result(req.ID, "null")
			return
		}
		server.result(req.ID, `"status"`)
	})

	sub, notifs := client.SubscribeScripthash()
	within(t, "Add", func() {
		for _, sh := range []string{"aa", "bb", "cc"} {
			assert.NoError(t, sub.Add(testContext(t), sh))
		}
	})
	for range 10 {
		server.notify("aa", "unread")
	}
	require.NoError(t, client.Ping(testContext(t))) // the notifications have been processed
	within(t, "Remove", func() { assert.NoError(t, sub.Remove("aa")) })

	server.notify("aa", "after Remove")
	server.notify("bb", "last")
	for {
		n := receive(t, notifs)
		require.NotEqual(t, "after Remove", n.Params[1])
		if n.Params[1] == "last" {
			break
		}
	}
}

func TestMalformedNotificationDoesNotEndSubscription(t *testing.T) {
	client, server := connect(t)
	server.serveRequests(func(req request) { server.result(req.ID, "null") })

	sub, notifs := client.SubscribeScripthash()
	require.NoError(t, sub.Add(testContext(t), "aa"))
	server.send(`{"method":"blockchain.scripthash.subscribe","params":[1,{}]}`)
	server.notify("aa", "good")
	assert.Equal(t, [2]string{"aa", "good"}, receive(t, notifs).Params)
}

func TestListUnspentBatch(t *testing.T) {
	client, server := connect(t)
	server.serve(func(line []byte) {
		var reqs []request
		if !assert.NoError(t, json.Unmarshal(line, &reqs)) {
			return
		}
		replies := make([]string, len(reqs))
		for i, req := range reqs {
			assert.Equal(t, "blockchain.scripthash.listunspent", req.Method)
			assert.Equal(t, string(TokenFilterInclude), req.Params[1])
			result := "[]"
			if req.Params[0] != "empty" {
				result = fmt.Sprintf(`[{"tx_hash":"%v-1","value":5},{"tx_hash":"%v-2","value":6}]`, req.Params[0], req.Params[0])
			}
			// Replies can come in any order.
			replies[len(reqs)-1-i] = fmt.Sprintf(`{"id":%d,"result":%s}`, req.ID, result)
		}
		server.send("[%s]", strings.Join(replies, ","))
	})

	utxos, err := client.ListUnspentBatch(testContext(t), []string{"aa", "empty", "bb"}, TokenFilterInclude)
	require.NoError(t, err)
	var got []string
	for _, u := range utxos {
		got = append(got, u.Scripthash+" "+u.Hash)
	}
	assert.Equal(t, []string{"aa aa-1", "aa aa-2", "bb bb-1", "bb bb-2"}, got)
}

func TestListUnspentBatchErrors(t *testing.T) {
	tests := []struct {
		name    string
		reply   string // %[1]d and %[2]d are the request IDs
		wantRPC bool
	}{
		{"one call failed", `[{"id":%[1]d,"result":[]},{"id":%[2]d,"error":{"code":7,"message":"bad"}}]`, true},
		{"whole batch rejected", `{"id":null,"error":{"code":7,"message":"bad"}}`, true},
		{"reply missing", `[{"id":%[1]d,"result":[]}]`, false},
		{"not a batch reply", `{"id":%[1]d,"result":[]}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, server := connect(t)
			server.serve(func(line []byte) {
				var reqs []request
				if assert.NoError(t, json.Unmarshal(line, &reqs)) {
					reply := strings.ReplaceAll(tc.reply, "%[1]d", fmt.Sprint(reqs[0].ID))
					server.send("%s", strings.ReplaceAll(reply, "%[2]d", fmt.Sprint(reqs[1].ID)))
				}
			})
			_, err := client.ListUnspentBatch(testContext(t), []string{"aa", "bb"})
			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrTimeout)
			var rpcErr *RPCError
			if assert.Equal(t, tc.wantRPC, errors.As(err, &rpcErr)) && tc.wantRPC {
				assert.Equal(t, RPCError{Code: 7, Message: "bad"}, *rpcErr)
			}
		})
	}
}

// TestStalledServer uses a pipe, which has no buffer: every write blocks until the peer reads.
func TestStalledServer(t *testing.T) {
	stalled := func(t *testing.T, writeTimeout time.Duration) *Client {
		conn, peer := net.Pipe()
		t.Cleanup(func() { peer.Close() })
		go func() {
			var req request
			line, _ := bufio.NewReader(peer).ReadBytes(nl)
			_ = json.Unmarshal(line, &req)
			fmt.Fprintf(peer, `{"id":%d,"result":["test-server","1.5.3"]}`+"\n", req.ID)
		}()
		transport := &TCPTransport{
			conn:           conn,
			responses:      make(chan []byte),
			errors:         make(chan error, 1),
			closed:         make(chan struct{}),
			writeTimeout:   writeTimeout,
			maxMessageSize: MaxMessageSize,
		}
		go transport.listen()
		client, err := newClient(testContext(t), transport)
		require.NoError(t, err)
		t.Cleanup(client.Shutdown)
		return client
	}

	t.Run("requests and Shutdown return", func(t *testing.T) {
		client := stalled(t, time.Hour)
		for range 2 { // the first is stuck in the write, the second waits behind it
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			within(t, "Ping", func() { assert.ErrorIs(t, client.Ping(ctx), ErrTimeout) })
			cancel()
		}
		within(t, "Shutdown", client.Shutdown)
	})

	t.Run("write timeout ends the connection", func(t *testing.T) {
		client := stalled(t, 50*time.Millisecond)
		within(t, "Ping", func() { assert.ErrorIs(t, client.Ping(context.Background()), ErrServerShutdown) })
		var netErr net.Error
		require.ErrorAs(t, receive(t, client.Error), &netErr)
		assert.True(t, netErr.Timeout())
	})
}

func TestRPCErrors(t *testing.T) {
	tests := []struct {
		name  string
		error string
		want  *RPCError
	}{
		{"object", `{"code":1,"message":"the transaction was rejected"}`, &RPCError{1, "the transaction was rejected"}},
		{"string", `"old style"`, &RPCError{0, "old style"}},
		{"something else", `[1]`, &RPCError{0, "[1]"}},
		{"null", `null`, nil},
		{"empty string", `""`, nil},
	}
	client, server := connect(t)
	server.serveRequests(func(req request) {
		server.send(`{"id":%d,"result":"txid","error":%s}`, req.ID, req.Params[0])
	})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			txid, err := client.BroadcastTransaction(testContext(t), tc.error)
			if tc.want == nil {
				require.NoError(t, err)
				assert.Equal(t, "txid", txid)
				return
			}
			var rpcErr *RPCError
			require.ErrorAs(t, err, &rpcErr)
			assert.Equal(t, tc.want, rpcErr)
		})
	}
}

// TestSubscriptionConcurrentUse is for the race detector.
func TestSubscriptionConcurrentUse(t *testing.T) {
	client, server := connect(t)
	server.serveRequests(func(req request) {
		server.result(req.ID, `"status"`)
		server.notify(req.Params[0].(string), "changed")
	})
	sub, _ := client.SubscribeScripthash()

	ctx := testContext(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			sh, address := fmt.Sprint("sh", i), fmt.Sprint("address", i)
			for range 50 {
				assert.NoError(t, sub.Add(ctx, sh, address))
				got, err := sub.GetAddress(sh)
				assert.NoError(t, err)
				assert.Equal(t, address, got)
				got, err = sub.GetScripthash(address)
				assert.NoError(t, err)
				assert.Equal(t, sh, got)
				assert.NoError(t, sub.Resubscribe(ctx))
				assert.NoError(t, sub.RemoveAddress(address))
			}
		})
	}
	wg.Wait()
	assert.Empty(t, sub.subscribedSH)
}

func TestResubscribeDoesNotDuplicate(t *testing.T) {
	client, server := connect(t)
	server.serveRequests(func(req request) { server.result(req.ID, `"status"`) })

	sub, notifs := client.SubscribeScripthash()
	ctx := testContext(t)
	require.NoError(t, sub.Add(ctx, "aa", "address"))
	require.NoError(t, sub.Add(ctx, "aa"))
	require.NoError(t, sub.Resubscribe(ctx))
	for range 3 {
		assert.Equal(t, [2]string{"aa", "status"}, receive(t, notifs).Params)
	}
	address, err := sub.GetAddress("aa")
	require.NoError(t, err)
	assert.Equal(t, "address", address)

	require.NoError(t, sub.Remove("aa"))
	assert.Error(t, sub.Remove("aa"))
	assert.Empty(t, sub.subscribedSH)
}

func TestMessageSizeLimit(t *testing.T) {
	old := MaxMessageSize
	MaxMessageSize = 10_000
	defer func() { MaxMessageSize = old }()
	client, server := connect(t)
	server.serveRequests(func(req request) {
		if req.Method == "server.banner" {
			server.result(req.ID, `"`+strings.Repeat("x", 9_000)+`"`)
			return
		}
		server.send("%s", strings.Repeat("x", 10_001))
	})

	banner, err := client.ServerBanner(testContext(t))
	require.NoError(t, err)
	assert.Len(t, banner, 9_000)
	assert.ErrorIs(t, client.Ping(testContext(t)), ErrServerShutdown)
	assert.ErrorIs(t, receive(t, client.Error), ErrMessageTooLarge)
}

func TestConnectReportsWhyTheHandshakeFailed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	go func() {
		if conn, err := ln.Accept(); err == nil {
			_, _ = bufio.NewReader(conn).ReadBytes(nl)
			conn.Close()
		}
	}()
	_, err = NewClientTCP(testContext(t), ln.Addr().String())
	assert.ErrorIs(t, err, ErrServerShutdown)
	assert.ErrorIs(t, err, io.EOF)
}
