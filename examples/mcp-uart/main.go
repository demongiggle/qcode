// mcp-uart bridges qcode (MCP client) to a local UART / COM port.
//
// qcode launches this binary as a stdio MCP server (see [mcp_servers.uart]
// in config.toml). The model then gets tools to send/receive raw bytes or
// text lines on the serial port. This process owns the port: qcode never
// touches hardware directly.
//
// Port selection: --port flag, else env UART_PORT / MCP_UART_PORT /
// SERIAL_PORT, else COM3 on Windows / /dev/ttyUSB0 elsewhere.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.bug.st/serial"
)

// idleGap is how long recv waits after the last chunk before returning what
// it has. Devices that dribble bytes slower than this can simply be read
// with repeated recv calls (chunks stay buffered in the channel).
const idleGap = 150 * time.Millisecond

type bridge struct {
	port    serial.Port
	desc    string // human-readable "COM3 @115200 8N1" for status output
	writeMu sync.Mutex

	rxCh chan []byte // filled by readerLoop; buffered so bursts don't block it
	done chan struct{}
}

func envOr(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func envOrDef(name, def string) string {
	if v := envOr(name); v != "" {
		return v
	}
	return def
}

func defaultPort() string {
	if v := envOr("UART_PORT", "MCP_UART_PORT", "SERIAL_PORT"); v != "" {
		return v
	}
	if runtime.GOOS == "windows" {
		return "COM3"
	}
	return "/dev/ttyUSB0"
}

func envInt(def int, names ...string) int {
	if v := envOr(names...); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func parseFlags() (portName string, baud, dataBits int, parityStr, stopStr string) {
	p := flag.String("port", defaultPort(), "serial port (COM3, /dev/ttyUSB0, /dev/ttyACM0, ...)")
	b := flag.Int("baud", envInt(115200, "UART_BAUD", "MCP_UART_BAUD"), "baud rate")
	db := flag.Int("data-bits", 8, "data bits (5-8)")
	par := flag.String("parity", envOrDef("UART_PARITY", "none"), "parity: none|odd|even|mark|space")
	sb := flag.String("stop-bits", envOrDef("UART_STOP_BITS", "1"), "stop bits: 1|1.5|2")
	flag.Parse()
	return *p, *b, *db, *par, *sb
}

func mapParity(s string) serial.Parity {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "odd":
		return serial.OddParity
	case "even":
		return serial.EvenParity
	case "mark":
		return serial.MarkParity
	case "space":
		return serial.SpaceParity
	default:
		return serial.NoParity
	}
}

func mapStopBits(s string) serial.StopBits {
	switch strings.TrimSpace(s) {
	case "1.5":
		return serial.OnePointFiveStopBits
	case "2":
		return serial.TwoStopBits
	default:
		return serial.OneStopBit
	}
}

func openPort(portName string, baud, dataBits int, parityStr, stopStr string) (serial.Port, error) {
	if dataBits < 5 || dataBits > 8 {
		dataBits = 8
	}
	mode := &serial.Mode{
		BaudRate: baud,
		DataBits: dataBits,
		Parity:   mapParity(parityStr),
		StopBits: mapStopBits(stopStr),
	}
	return serial.Open(portName, mode)
}

// readerLoop is the only goroutine that reads the port. It runs for the
// lifetime of the process, so no Read ever blocks past a tool timeout and
// unsolicited device output (boot logs, telemetry) is buffered, not lost.
func (b *bridge) readerLoop() {
	buf := make([]byte, 512)
	for {
		n, err := b.port.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			select {
			case b.rxCh <- chunk:
			default:
				// Buffer full: drop the oldest chunk to make room rather
				// than blocking the reader (which would stall the port).
				select {
				case <-b.rxCh:
				default:
				}
				select {
				case b.rxCh <- chunk:
				default:
					log.Printf("mcp-uart: rx buffer full, dropped %d bytes", n)
				}
			}
		}
		if err != nil {
			select {
			case <-b.done:
			default:
				log.Printf("mcp-uart: read loop ended: %v", err)
			}
			return
		}
	}
}

func (b *bridge) clearRx() {
	for {
		select {
		case <-b.rxCh:
		default:
			return
		}
	}
}

// collect waits up to timeout for the first chunk, then keeps reading until
// idleGap passes with no new data (or maxBytes / deadline hits).
func (b *bridge) collect(timeout time.Duration, maxBytes int) []byte {
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	if timeout <= 0 {
		timeout = time.Second
	}
	if timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	var out []byte

	// Phase 1: wait for first data.
	remain := time.Until(deadline)
	if remain <= 0 {
		return out
	}
	select {
	case chunk := <-b.rxCh:
		out = append(out, chunk...)
		if len(out) >= maxBytes {
			return out[:maxBytes]
		}
	case <-time.After(remain):
		return out // timeout with no data = empty result, not an error
	}

	// Phase 2: drain until quiet.
	for {
		idle := time.Until(deadline)
		if idle > idleGap {
			idle = idleGap
		}
		if idle <= 0 {
			return out
		}
		select {
		case chunk := <-b.rxCh:
			out = append(out, chunk...)
			if len(out) >= maxBytes {
				return out[:maxBytes]
			}
		case <-time.After(idle):
			return out
		}
	}
}

func (b *bridge) writeAll(data []byte) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.port == nil {
		return errors.New("serial port not open")
	}
	written := 0
	for written < len(data) {
		n, err := b.port.Write(data[written:])
		written += n
		if err != nil {
			return fmt.Errorf("write uart: %w", err)
		}
		if n == 0 {
			return errors.New("write uart: no progress")
		}
	}
	if err := b.port.Drain(); err != nil {
		return fmt.Errorf("drain uart: %w", err)
	}
	return nil
}

func okText(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

func errText(msg string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: msg}},
	}, nil, nil
}

func formatBytes(data []byte) string {
	if len(data) == 0 {
		return "(no data)"
	}
	return fmt.Sprintf("%d bytes\nhex: %s\ntext: %q", len(data), hex.EncodeToString(data), string(data))
}

// addLineEnding appends LF/CRLF unless disabled or already terminated.
// newline is a pointer so "omitted" (nil -> append) differs from "false".
func addLineEnding(data string, newline *bool, kind string) string {
	if newline != nil && !*newline {
		return data
	}
	if strings.HasSuffix(data, "\n") {
		return data
	}
	if strings.EqualFold(strings.TrimSpace(kind), "crlf") {
		return data + "\r\n"
	}
	return data + "\n"
}

// ---- tool inputs ----

type sendTextInput struct {
	Text       string `json:"text" jsonschema:"Text to send to the device"`
	Newline    *bool  `json:"newline,omitempty" jsonschema:"Append a line ending after the text (default true; set false to send exactly as-is)"`
	LineEnding string `json:"line_ending,omitempty" jsonschema:"lf (default) or crlf"`
}

type sendHexInput struct {
	Hex string `json:"hex" jsonschema:"Bytes to send as hex, e.g. 01 03 00 00 or 01030000"`
}

type recvInput struct {
	TimeoutMs int `json:"timeout_ms,omitempty" jsonschema:"Max wait for first data in ms (default 1000, max 30000). Returns after ~150ms of quiet once data starts arriving."`
	MaxBytes  int `json:"max_bytes,omitempty" jsonschema:"Maximum bytes to read (default 4096)"`
}

type sendRecvInput struct {
	Text       string `json:"text" jsonschema:"Text to send (line ending appended by default)"`
	Newline    *bool  `json:"newline,omitempty" jsonschema:"Append a line ending (default true)"`
	LineEnding string `json:"line_ending,omitempty" jsonschema:"lf (default) or crlf"`
	TimeoutMs  int    `json:"timeout_ms,omitempty" jsonschema:"Max wait for the reply in ms (default 1000)"`
	MaxBytes   int    `json:"max_bytes,omitempty" jsonschema:"Maximum reply bytes (default 4096)"`
}

type statusInput struct{}

func (b *bridge) sendText(_ context.Context, _ *mcp.CallToolRequest, in sendTextInput) (*mcp.CallToolResult, any, error) {
	data := addLineEnding(in.Text, in.Newline, in.LineEnding)
	if err := b.writeAll([]byte(data)); err != nil {
		return errText(err.Error())
	}
	return okText(fmt.Sprintf("sent %d bytes: %q", len(data), data))
}

func (b *bridge) sendHexImpl(_ context.Context, _ *mcp.CallToolRequest, in sendHexInput) (*mcp.CallToolResult, any, error) {
	s := strings.TrimSpace(in.Hex)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, ":", "")
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "")
	if s == "" {
		return errText("hex must not be empty")
	}
	if len(s)%2 == 1 {
		return errText("hex string must have an even number of digits")
	}
	data, err := hex.DecodeString(s)
	if err != nil {
		return errText("invalid hex: " + err.Error())
	}
	if err := b.writeAll(data); err != nil {
		return errText(err.Error())
	}
	return okText(fmt.Sprintf("sent %d bytes: %s", len(data), hex.EncodeToString(data)))
}

func (b *bridge) recv(_ context.Context, _ *mcp.CallToolRequest, in recvInput) (*mcp.CallToolResult, any, error) {
	to := in.TimeoutMs
	if to <= 0 {
		to = 1000
	}
	data := b.collect(time.Duration(to)*time.Millisecond, in.MaxBytes)
	return okText(formatBytes(data))
}

func (b *bridge) sendAndRecv(_ context.Context, _ *mcp.CallToolRequest, in sendRecvInput) (*mcp.CallToolResult, any, error) {
	data := addLineEnding(in.Text, in.Newline, in.LineEnding)
	b.clearRx() // drop stale unsolicited output so the reply is unambiguous
	if err := b.writeAll([]byte(data)); err != nil {
		return errText(err.Error())
	}
	to := in.TimeoutMs
	if to <= 0 {
		to = 1000
	}
	reply := b.collect(time.Duration(to)*time.Millisecond, in.MaxBytes)
	return okText(fmt.Sprintf("sent %d bytes: %q\nreply: %s", len(data), data, formatBytes(reply)))
}

func newServer(b *bridge) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "mcp-uart", Version: "v0.1.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "uart_status",
		Description: "Report the UART bridge configuration and how many received chunks are currently buffered.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, any, error) {
		state := "open"
		if b.port == nil {
			state = "not open"
		}
		return okText(fmt.Sprintf("uart bridge %s: %s, %d buffered chunk(s) waiting", state, b.desc, len(b.rxCh)))
	})
	mcp.AddTool(server, &mcp.Tool{Name: "uart_send_text", Description: "Send text to the serial device. A line ending is appended unless newline=false or the text already ends with one."}, b.sendText)
	mcp.AddTool(server, &mcp.Tool{Name: "uart_send_hex", Description: "Send raw bytes given as a hex string (e.g. 010300000001F9 for a Modbus RTU frame)."}, b.sendHexImpl)
	mcp.AddTool(server, &mcp.Tool{Name: "uart_recv", Description: "Wait for incoming bytes from the device and return them as hex + text. An empty result means nothing arrived within the timeout."}, b.recv)
	mcp.AddTool(server, &mcp.Tool{Name: "uart_send_recv", Description: "Send a text line, then wait for the reply. For request/response devices, REPLs and AT-command modems. Stale buffered output is discarded before sending."}, b.sendAndRecv)
	return server
}

func parityLetter(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "odd":
		return "O"
	case "even":
		return "E"
	case "mark":
		return "M"
	case "space":
		return "S"
	default:
		return "N"
	}
}

func main() {
	portName, baud, dataBits, parityStr, stopStr := parseFlags()
	if dataBits < 5 || dataBits > 8 {
		dataBits = 8
	}

	// Log to stderr only — stdout belongs to the MCP stdio transport.
	port, err := openPort(portName, baud, dataBits, parityStr, stopStr)
	if err != nil {
		log.Fatalf("mcp-uart: open %s: %v", portName, err)
	}
	b := &bridge{
		port: port,
		desc: fmt.Sprintf("%s @ %d baud, %d%s%s", portName, baud, dataBits, parityLetter(parityStr), stopStr),
		rxCh: make(chan []byte, 128),
		done: make(chan struct{}),
	}
	go b.readerLoop()
	log.Printf("mcp-uart: opened %s", b.desc)

	if err := newServer(b).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatalf("mcp-uart: %v", err)
	}
	close(b.done)
	_ = port.Close()
}
