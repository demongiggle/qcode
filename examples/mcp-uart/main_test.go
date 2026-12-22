package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.bug.st/serial"
)

// fakePort is a loopback serial.Port: two pipe ends wired like a shorted
// TX/RX test plug — everything the bridge writes becomes readable right
// back, mimicking a device that echoes everything.
type fakePort struct {
	r   *os.File // bridge reads here (device TX -> bridge RX)
	w   *os.File // bridge writes here (bridge TX -> device RX, looped back)
	all []byte
}

func (f *fakePort) Read(p []byte) (int, error)  { return f.r.Read(p) }
func (f *fakePort) Write(p []byte) (int, error) { f.all = append(f.all, p...); return f.w.Write(p) }
func (f *fakePort) Close() error {
	_ = f.r.Close()
	return f.w.Close()
}
func (f *fakePort) SetMode(*serial.Mode) error { return nil }
func (f *fakePort) Drain() error               { return nil }
func (f *fakePort) ResetInputBuffer() error    { return nil }
func (f *fakePort) ResetOutputBuffer() error   { return nil }
func (f *fakePort) SetDTR(bool) error          { return nil }
func (f *fakePort) SetRTS(bool) error          { return nil }
func (f *fakePort) GetModemStatusBits() (*serial.ModemStatusBits, error) {
	return &serial.ModemStatusBits{}, nil
}
func (f *fakePort) SetModemStatusBits(*serial.ModemOutputBits) error { return nil }
func (f *fakePort) Break(time.Duration) error                        { return nil }
func (f *fakePort) SetReadTimeout(time.Duration) error               { return nil }

var _ serial.Port = (*fakePort)(nil)

func loopbackBridge(t *testing.T) (*bridge, io.Closer) {
	t.Helper()
	// One pipe, both directions looped: bridge TX writes into w, bridge RX
	// reads from r, and a copier shuttles w's input back into r — exactly
	// what a TX-RX short does on real hardware.
	rRead, rWrite, err := os.Pipe() // bridge reads from rRead
	if err != nil {
		t.Fatal(err)
	}
	wRead, wWrite, err := os.Pipe() // bridge writes to wWrite
	if err != nil {
		t.Fatal(err)
	}
	fp := &fakePort{r: rRead, w: wWrite}
	go func() {
		_, _ = io.Copy(rWrite, wRead)
	}()
	b := &bridge{
		port: fp,
		desc: "LOOPBACK @ 115200 baud, 8N1",
		rxCh: make(chan []byte, 128),
		done: make(chan struct{}),
	}
	go b.readerLoop()
	return b, &multiCloser{closers: []io.Closer{rWrite, wRead}}
}

type multiCloser struct{ closers []io.Closer }

func (m *multiCloser) Close() error {
	for _, c := range m.closers {
		_ = c.Close()
	}
	return nil
}

func connectClient(t *testing.T, b *bridge) (*mcp.ClientSession, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newServer(b).Connect(ctx, serverTransport, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "uart-test", Version: "v0.1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session, cancel
}

func callText(t *testing.T, session *mcp.ClientSession, ctx context.Context, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestUartBridge(t *testing.T) {
	b, closer := loopbackBridge(t)
	defer closer.Close()
	defer close(b.done)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	session, _ := connectClient(t, b)
	_ = session

	// Use a fresh session wired to the same server for the actual calls.
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	srv := newServer(b)
	server, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "uart-test2", Version: "v0.1.0"}, nil)
	sess, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"uart_status": false, "uart_send_text": false, "uart_send_hex": false, "uart_recv": false, "uart_send_recv": false}
	for _, tool := range tools.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("missing tool %s", name)
		}
	}

	t.Run("status", func(t *testing.T) {
		text, isErr := callText(t, sess, ctx, "uart_status", map[string]any{})
		if isErr || !strings.Contains(text, "LOOPBACK") || !strings.Contains(text, "115200") {
			t.Fatalf("status = %q isErr=%v", text, isErr)
		}
	})

	t.Run("send_text appends newline and loopback echoes", func(t *testing.T) {
		text, isErr := callText(t, sess, ctx, "uart_send_text", map[string]any{"text": "HELLO"})
		if isErr || !strings.Contains(text, "sent 6 bytes") {
			t.Fatalf("send_text = %q isErr=%v", text, isErr)
		}
		got, isErr := callText(t, sess, ctx, "uart_recv", map[string]any{"timeout_ms": 1000})
		if isErr || !strings.Contains(got, "HELLO") {
			t.Fatalf("recv after send = %q isErr=%v", got, isErr)
		}
	})

	t.Run("send_hex and newline=false are exact", func(t *testing.T) {
		text, isErr := callText(t, sess, ctx, "uart_send_text", map[string]any{"text": "NOEOL", "newline": false})
		if isErr || !strings.Contains(text, "sent 5 bytes") {
			t.Fatalf("send_text no-eol = %q isErr=%v", text, isErr)
		}
		got, _ := callText(t, sess, ctx, "uart_recv", map[string]any{"timeout_ms": 1000})
		// Loopback returns exactly what was written: NOEOL with no LF.
		if !strings.Contains(got, "NOEOL") || strings.Contains(got, "\\n") {
			// %q escapes newline as \n inside the quoted text; absence proves no LF appended.
			if strings.Contains(got, "NOEOL\\n") {
				t.Fatalf("newline=false still appended LF: %q", got)
			}
		}
		text, isErr = callText(t, sess, ctx, "uart_send_hex", map[string]any{"hex": "01 03"})
		if isErr || !strings.Contains(text, "sent 2 bytes") {
			t.Fatalf("send_hex = %q isErr=%v", text, isErr)
		}
		got, _ = callText(t, sess, ctx, "uart_recv", map[string]any{"timeout_ms": 1000})
		if !strings.Contains(got, "0103") {
			t.Fatalf("recv hex = %q, want hex 0103", got)
		}
	})

	t.Run("send_recv round trip", func(t *testing.T) {
		text, isErr := callText(t, sess, ctx, "uart_send_recv", map[string]any{"text": "PING", "timeout_ms": 1500})
		if isErr || !strings.Contains(text, "PING") {
			t.Fatalf("send_recv = %q isErr=%v", text, isErr)
		}
	})

	t.Run("recv timeout is empty, not an error", func(t *testing.T) {
		text, isErr := callText(t, sess, ctx, "uart_recv", map[string]any{"timeout_ms": 200})
		if isErr || !strings.Contains(text, "(no data)") {
			t.Fatalf("empty recv = %q isErr=%v", text, isErr)
		}
	})

	t.Run("invalid hex is a tool error", func(t *testing.T) {
		_, isErr := callText(t, sess, ctx, "uart_send_hex", map[string]any{"hex": "zz"})
		if !isErr {
			t.Fatalf("expected tool error for invalid hex")
		}
		_, isErr = callText(t, sess, ctx, "uart_send_hex", map[string]any{"hex": "abc"})
		if !isErr {
			t.Fatalf("expected tool error for odd-length hex")
		}
	})
}
