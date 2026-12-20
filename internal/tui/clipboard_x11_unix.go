//go:build unix && !darwin

package tui

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"qcode/internal/llm"
)

const (
	x11OpCreateWindow      byte = 1
	x11OpInternAtom        byte = 16
	x11OpDeleteProperty    byte = 19
	x11OpGetProperty       byte = 20
	x11OpGetSelectionOwner byte = 23
	x11OpConvertSelection  byte = 24

	x11EventPropertyNotify  byte = 28
	x11EventSelectionNotify byte = 31

	x11ClassInputOnly      uint16 = 2
	x11CWEventMask         uint32 = 0x00000800
	x11EventPropertyChange uint32 = 0x00400000
	x11PropertyNewValue    byte   = 0

	x11AuthFamilyInternet  uint16 = 0
	x11AuthFamilyInternet6 uint16 = 6
	x11AuthFamilyLocal     uint16 = 256
	x11AuthFamilyWild      uint16 = 65535

	// 256K 32-bit words = 1 MiB per GetProperty chunk.
	x11PropertyChunkWords uint32 = 262144
)

type x11DisplayTarget struct {
	network    string
	addrs      []string
	host       string
	displayNum string
	screen     int
}

func parseX11Display(display string) (x11DisplayTarget, error) {
	if display == "" {
		return x11DisplayTarget{}, errors.New("DISPLAY is not set")
	}
	// Direct Unix socket path (e.g. /tmp/launch-xxx/org.x:0 or /path/to/sock).
	if strings.HasPrefix(display, "/") {
		if info, err := os.Stat(display); err == nil && info.Mode()&os.ModeSocket != 0 {
			return x11DisplayTarget{
				network:    "unix",
				addrs:      []string{display},
				displayNum: "0",
			}, nil
		}
	}

	colon := strings.LastIndex(display, ":")
	if colon < 0 {
		return x11DisplayTarget{}, fmt.Errorf("invalid DISPLAY %q", display)
	}
	host := display[:colon]
	rest := display[colon+1:]
	if rest == "" {
		return x11DisplayTarget{}, fmt.Errorf("invalid DISPLAY %q", display)
	}

	numStr := rest
	screen := 0
	if dot := strings.Index(rest, "."); dot >= 0 {
		numStr = rest[:dot]
		if dot+1 < len(rest) {
			s, err := strconv.Atoi(rest[dot+1:])
			if err != nil || s < 0 {
				return x11DisplayTarget{}, fmt.Errorf("invalid DISPLAY screen in %q", display)
			}
			screen = s
		}
	}
	displayNum, err := strconv.Atoi(numStr)
	if err != nil || displayNum < 0 {
		return x11DisplayTarget{}, fmt.Errorf("invalid DISPLAY number in %q", display)
	}

	if host == "" || host == "unix" {
		sockPath := fmt.Sprintf("/tmp/.X11-unix/X%d", displayNum)
		addrs := []string{sockPath}
		if runtime.GOOS == "linux" {
			addrs = append(addrs, "\x00"+sockPath)
		}
		return x11DisplayTarget{
			network:    "unix",
			addrs:      addrs,
			host:       "",
			displayNum: numStr,
			screen:     screen,
		}, nil
	}

	tcpHost := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	return x11DisplayTarget{
		network:    "tcp",
		addrs:      []string{net.JoinHostPort(tcpHost, strconv.Itoa(6000+displayNum))},
		host:       tcpHost,
		displayNum: numStr,
		screen:     screen,
	}, nil
}

type x11AuthEntry struct {
	family  uint16
	address []byte
	number  string
	name    []byte
	data    []byte
}

func readXAuthority(host, displayNum string) ([]byte, []byte) {
	path := os.Getenv("XAUTHORITY")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil, nil
		}
		path = filepath.Join(home, ".Xauthority")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	return matchXAuthority(raw, host, displayNum)
}

func matchXAuthority(raw []byte, host, displayNum string) ([]byte, []byte) {
	entries := parseXAuthority(raw)
	hostname, _ := os.Hostname()
	isLocal := host == "" || host == "unix" || host == "localhost" || host == "127.0.0.1" || host == "::1"

	var targetIP net.IP
	if !isLocal {
		targetIP = net.ParseIP(host)
	}

	var fallback *x11AuthEntry
	for i := range entries {
		e := &entries[i]
		if e.number != "" && e.number != displayNum {
			continue
		}
		switch e.family {
		case x11AuthFamilyWild:
			return e.name, e.data
		case x11AuthFamilyLocal:
			if isLocal {
				if string(e.address) == hostname || len(e.address) == 0 {
					return e.name, e.data
				}
				if fallback == nil {
					fallback = e
				}
			}
		case x11AuthFamilyInternet:
			if len(e.address) == 4 && targetIP != nil {
				if ip4 := targetIP.To4(); ip4 != nil && bytes.Equal(ip4, e.address) {
					return e.name, e.data
				}
			}
		case x11AuthFamilyInternet6:
			if len(e.address) == 16 && targetIP != nil {
				if ip16 := targetIP.To16(); ip16 != nil && bytes.Equal(ip16, e.address) {
					return e.name, e.data
				}
			}
		}
	}
	if fallback != nil {
		return fallback.name, fallback.data
	}
	return nil, nil
}

func parseXAuthority(raw []byte) []x11AuthEntry {
	var out []x11AuthEntry
	off := 0
	readCounted := func() ([]byte, bool) {
		if off+2 > len(raw) {
			return nil, false
		}
		n := int(binary.BigEndian.Uint16(raw[off : off+2]))
		off += 2
		if off+n > len(raw) {
			return nil, false
		}
		b := raw[off : off+n]
		off += n
		return b, true
	}
	for off+2 <= len(raw) {
		family := binary.BigEndian.Uint16(raw[off : off+2])
		off += 2
		addr, ok := readCounted()
		if !ok {
			break
		}
		num, ok := readCounted()
		if !ok {
			break
		}
		name, ok := readCounted()
		if !ok {
			break
		}
		data, ok := readCounted()
		if !ok {
			break
		}
		out = append(out, x11AuthEntry{
			family:  family,
			address: addr,
			number:  string(num),
			name:    name,
			data:    data,
		})
	}
	return out
}

type x11Client struct {
	conn           net.Conn
	seq            uint16
	resourceIDBase uint32
	rootWindow     uint32
	events         [][32]byte
}

func x11ClipboardImage(ctx context.Context, display string) (llm.Image, error) {
	target, err := parseX11Display(display)
	if err != nil {
		return llm.Image{}, err
	}
	var conn net.Conn
	var dialErr error
	var dialer net.Dialer
	for _, addr := range target.addrs {
		conn, dialErr = dialer.DialContext(ctx, target.network, addr)
		if dialErr == nil {
			break
		}
	}
	if dialErr != nil {
		return llm.Image{}, dialErr
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
		_ = conn.Close()
	})
	defer stop()

	authName, authData := readXAuthority(target.host, target.displayNum)
	client, err := x11Handshake(conn, authName, authData, target.screen)
	if err != nil {
		return llm.Image{}, err
	}

	atomClipboard, err := client.internAtom("CLIPBOARD")
	if err != nil {
		return llm.Image{}, err
	}
	owner, err := client.getSelectionOwner(atomClipboard)
	if err != nil {
		return llm.Image{}, err
	}
	if owner == 0 {
		return llm.Image{}, errNoClipboardImage
	}

	atomTargets, err := client.internAtom("TARGETS")
	if err != nil {
		return llm.Image{}, err
	}
	atomINCR, err := client.internAtom("INCR")
	if err != nil {
		return llm.Image{}, err
	}
	atomProp, err := client.internAtom("QCODE_CLIPBOARD")
	if err != nil {
		return llm.Image{}, err
	}

	supportedAtoms := make(map[uint32]string, len(supportedImageMIMEs))
	atomByMIME := make(map[string]uint32, len(supportedImageMIMEs))
	for _, mime := range supportedImageMIMEs {
		a, err := client.internAtom(mime)
		if err != nil {
			return llm.Image{}, err
		}
		supportedAtoms[a] = mime
		atomByMIME[mime] = a
	}

	wid := client.resourceIDBase
	if err := client.createWindow(wid); err != nil {
		return llm.Image{}, err
	}

	// Query TARGETS first to select the preferred supported image MIME type.
	selectedAtom := uint32(0)
	if err := client.convertSelection(wid, atomClipboard, atomTargets, atomProp); err != nil {
		return llm.Image{}, err
	}
	prop, err := client.waitSelectionNotify(wid, atomClipboard, atomTargets)
	if err != nil {
		return llm.Image{}, err
	}
	if prop != 0 {
		_, format, rawTargets, err := client.readFullProperty(wid, prop, 1<<20)
		if err != nil {
			return llm.Image{}, err
		}
		if format == 32 && len(rawTargets) >= 4 {
			var offered []string
			for i := 0; i+4 <= len(rawTargets); i += 4 {
				a := binary.LittleEndian.Uint32(rawTargets[i : i+4])
				if mime, ok := supportedAtoms[a]; ok {
					offered = append(offered, mime)
				}
			}
			chosen := selectImageMIME(offered)
			if chosen == "" {
				return llm.Image{}, errNoClipboardImage
			}
			selectedAtom = atomByMIME[chosen]
		}
	}
	if selectedAtom == 0 {
		// Fallback for minimal clipboard owners that do not answer TARGETS.
		selectedAtom = atomByMIME["image/png"]
	}

	if err := client.convertSelection(wid, atomClipboard, selectedAtom, atomProp); err != nil {
		return llm.Image{}, err
	}
	prop, err = client.waitSelectionNotify(wid, atomClipboard, selectedAtom)
	if err != nil {
		return llm.Image{}, err
	}
	if prop == 0 {
		return llm.Image{}, errNoClipboardImage
	}

	propType, _, data, err := client.readFullProperty(wid, prop, llm.MaxImageSize+1)
	if err != nil {
		return llm.Image{}, err
	}
	if propType == atomINCR {
		data, err = client.readINCR(wid, prop)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return llm.Image{}, errors.New("clipboard read timed out")
			}
			return llm.Image{}, err
		}
	}
	if len(data) == 0 {
		return llm.Image{}, errNoClipboardImage
	}
	return llm.ReadImage(bytes.NewReader(data))
}

func x11Handshake(conn net.Conn, authName, authData []byte, screen int) (*x11Client, error) {
	req := make([]byte, 12+pad4(len(authName))+pad4(len(authData)))
	req[0] = 'l' // little-endian
	binary.LittleEndian.PutUint16(req[2:4], 11)
	binary.LittleEndian.PutUint16(req[4:6], 0)
	binary.LittleEndian.PutUint16(req[6:8], uint16(len(authName)))
	binary.LittleEndian.PutUint16(req[8:10], uint16(len(authData)))
	copy(req[12:], authName)
	copy(req[12+pad4(len(authName)):], authData)

	if err := writeAll(conn, req); err != nil {
		return nil, err
	}

	var hdr [8]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return nil, err
	}
	addWords := int(binary.LittleEndian.Uint16(hdr[6:8]))
	body := make([]byte, addWords*4)
	if _, err := io.ReadFull(conn, body); err != nil {
		return nil, err
	}
	if hdr[0] != 1 {
		reasonLen := int(hdr[1])
		if reasonLen > len(body) {
			reasonLen = len(body)
		}
		reason := strings.TrimSpace(string(body[:reasonLen]))
		if reason == "" {
			return nil, fmt.Errorf("X11 connection rejected (status %d)", hdr[0])
		}
		return nil, fmt.Errorf("X11 connection rejected: %s", reason)
	}
	if len(body) < 32 {
		return nil, errors.New("X11 setup reply truncated")
	}

	resBase := binary.LittleEndian.Uint32(body[4:8])
	vendorLen := int(binary.LittleEndian.Uint16(body[16:18]))
	numRoots := int(body[20])
	numFormats := int(body[21])

	off := 32 + pad4(vendorLen) + 8*numFormats
	if numRoots == 0 || off+40 > len(body) {
		return nil, errors.New("X11 setup reply missing screen info")
	}

	var rootWindow uint32
	for i := 0; i < numRoots && off+40 <= len(body); i++ {
		win := binary.LittleEndian.Uint32(body[off : off+4])
		if i == 0 || i == screen {
			rootWindow = win
		}
		if i == screen {
			break
		}
		numDepths := int(body[off+39])
		off += 40
		for d := 0; d < numDepths && off+8 <= len(body); d++ {
			numVisuals := int(binary.LittleEndian.Uint16(body[off+2 : off+4]))
			off += 8 + numVisuals*24
		}
	}
	if rootWindow == 0 {
		return nil, errors.New("X11 setup reply had empty root window")
	}

	return &x11Client{
		conn:           conn,
		resourceIDBase: resBase,
		rootWindow:     rootWindow,
	}, nil
}

func (c *x11Client) sendRequest(req []byte) (uint16, error) {
	if err := writeAll(c.conn, req); err != nil {
		return 0, err
	}
	c.seq++
	return c.seq, nil
}

func (c *x11Client) readPacket() ([32]byte, []byte, error) {
	var hdr [32]byte
	if _, err := io.ReadFull(c.conn, hdr[:]); err != nil {
		return hdr, nil, err
	}
	if hdr[0] == 1 {
		extraWords := int(binary.LittleEndian.Uint32(hdr[4:8]))
		if extraWords < 0 || extraWords > (llm.MaxImageSize/4)+4096 {
			return hdr, nil, fmt.Errorf("X11 reply too large (%d words)", extraWords)
		}
		if extraWords == 0 {
			return hdr, nil, nil
		}
		extra := make([]byte, extraWords*4)
		if _, err := io.ReadFull(c.conn, extra); err != nil {
			return hdr, nil, err
		}
		return hdr, extra, nil
	}
	return hdr, nil, nil
}

func (c *x11Client) waitReply(wantSeq uint16) ([32]byte, []byte, error) {
	for {
		hdr, extra, err := c.readPacket()
		if err != nil {
			return hdr, nil, err
		}
		switch hdr[0] {
		case 0:
			errSeq := binary.LittleEndian.Uint16(hdr[2:4])
			if errSeq == wantSeq {
				return hdr, nil, fmt.Errorf("X11 error code %d (major %d)", hdr[1], hdr[10])
			}
		case 1:
			replySeq := binary.LittleEndian.Uint16(hdr[2:4])
			if replySeq == wantSeq {
				return hdr, extra, nil
			}
		default:
			c.events = append(c.events, hdr)
		}
	}
}

func (c *x11Client) nextEvent() ([32]byte, error) {
	if len(c.events) > 0 {
		ev := c.events[0]
		c.events = c.events[1:]
		return ev, nil
	}
	for {
		hdr, _, err := c.readPacket()
		if err != nil {
			return hdr, err
		}
		switch hdr[0] {
		case 0:
			return hdr, fmt.Errorf("X11 error code %d (major %d)", hdr[1], hdr[10])
		case 1:
			continue
		default:
			return hdr, nil
		}
	}
}

func (c *x11Client) internAtom(name string) (uint32, error) {
	padded := pad4(len(name))
	req := make([]byte, 8+padded)
	req[0] = x11OpInternAtom
	req[1] = 0 // only-if-exists = false
	binary.LittleEndian.PutUint16(req[2:4], uint16(len(req)/4))
	binary.LittleEndian.PutUint16(req[4:6], uint16(len(name)))
	copy(req[8:], name)

	seq, err := c.sendRequest(req)
	if err != nil {
		return 0, err
	}
	hdr, _, err := c.waitReply(seq)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(hdr[8:12]), nil
}

func (c *x11Client) getSelectionOwner(selection uint32) (uint32, error) {
	var req [8]byte
	req[0] = x11OpGetSelectionOwner
	binary.LittleEndian.PutUint16(req[2:4], 2)
	binary.LittleEndian.PutUint32(req[4:8], selection)

	seq, err := c.sendRequest(req[:])
	if err != nil {
		return 0, err
	}
	hdr, _, err := c.waitReply(seq)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(hdr[8:12]), nil
}

func (c *x11Client) createWindow(wid uint32) error {
	var req [36]byte
	req[0] = x11OpCreateWindow
	req[1] = 0 // depth = CopyFromParent
	binary.LittleEndian.PutUint16(req[2:4], 9)
	binary.LittleEndian.PutUint32(req[4:8], wid)
	binary.LittleEndian.PutUint32(req[8:12], c.rootWindow)
	binary.LittleEndian.PutUint16(req[16:18], 1) // width
	binary.LittleEndian.PutUint16(req[18:20], 1) // height
	binary.LittleEndian.PutUint16(req[22:24], x11ClassInputOnly)
	binary.LittleEndian.PutUint32(req[28:32], x11CWEventMask)
	binary.LittleEndian.PutUint32(req[32:36], x11EventPropertyChange)
	_, err := c.sendRequest(req[:])
	return err
}

func (c *x11Client) convertSelection(wid, selection, target, property uint32) error {
	var req [24]byte
	req[0] = x11OpConvertSelection
	binary.LittleEndian.PutUint16(req[2:4], 6)
	binary.LittleEndian.PutUint32(req[4:8], wid)
	binary.LittleEndian.PutUint32(req[8:12], selection)
	binary.LittleEndian.PutUint32(req[12:16], target)
	binary.LittleEndian.PutUint32(req[16:20], property)
	binary.LittleEndian.PutUint32(req[20:24], 0) // CurrentTime
	_, err := c.sendRequest(req[:])
	return err
}

func (c *x11Client) deleteProperty(wid, property uint32) error {
	var req [12]byte
	req[0] = x11OpDeleteProperty
	binary.LittleEndian.PutUint16(req[2:4], 3)
	binary.LittleEndian.PutUint32(req[4:8], wid)
	binary.LittleEndian.PutUint32(req[8:12], property)
	_, err := c.sendRequest(req[:])
	return err
}

func (c *x11Client) getProperty(wid, property uint32, longOffset, longLength uint32) (uint32, uint8, uint32, []byte, error) {
	var req [24]byte
	req[0] = x11OpGetProperty
	req[1] = 0 // delete = false
	binary.LittleEndian.PutUint16(req[2:4], 6)
	binary.LittleEndian.PutUint32(req[4:8], wid)
	binary.LittleEndian.PutUint32(req[8:12], property)
	binary.LittleEndian.PutUint32(req[12:16], 0) // AnyPropertyType
	binary.LittleEndian.PutUint32(req[16:20], longOffset)
	binary.LittleEndian.PutUint32(req[20:24], longLength)

	seq, err := c.sendRequest(req[:])
	if err != nil {
		return 0, 0, 0, nil, err
	}
	hdr, extra, err := c.waitReply(seq)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	format := hdr[1]
	propType := binary.LittleEndian.Uint32(hdr[8:12])
	bytesAfter := binary.LittleEndian.Uint32(hdr[12:16])
	valueLen := binary.LittleEndian.Uint32(hdr[16:20])
	byteLen := int(valueLen) * int(format/8)
	if byteLen > len(extra) {
		byteLen = len(extra)
	}
	return propType, format, bytesAfter, extra[:byteLen], nil
}

func (c *x11Client) readFullProperty(wid, property uint32, maxBytes int) (uint32, uint8, []byte, error) {
	var buf []byte
	var propType uint32
	var format uint8
	for {
		longOffset := uint32(len(buf) / 4)
		pt, fmtBits, bytesAfter, chunk, err := c.getProperty(wid, property, longOffset, x11PropertyChunkWords)
		if err != nil {
			return 0, 0, nil, err
		}
		if len(buf) == 0 {
			propType = pt
			format = fmtBits
		}
		buf = append(buf, chunk...)
		if len(buf) > maxBytes {
			_ = c.deleteProperty(wid, property)
			return propType, format, buf, fmt.Errorf("image exceeds the %d MiB limit", llm.MaxImageSize>>20)
		}
		if bytesAfter == 0 || len(chunk) == 0 {
			break
		}
	}
	if err := c.deleteProperty(wid, property); err != nil {
		return propType, format, buf, err
	}
	return propType, format, buf, nil
}

func (c *x11Client) waitSelectionNotify(wid, selection, target uint32) (uint32, error) {
	for {
		ev, err := c.nextEvent()
		if err != nil {
			return 0, err
		}
		if ev[0]&0x7f != x11EventSelectionNotify {
			continue
		}
		reqWin := binary.LittleEndian.Uint32(ev[8:12])
		evSel := binary.LittleEndian.Uint32(ev[12:16])
		evTarget := binary.LittleEndian.Uint32(ev[16:20])
		if reqWin == wid && evSel == selection && evTarget == target {
			return binary.LittleEndian.Uint32(ev[20:24]), nil
		}
	}
}

func (c *x11Client) readINCR(wid, property uint32) ([]byte, error) {
	var buf []byte
	for {
		ev, err := c.nextEvent()
		if err != nil {
			return nil, err
		}
		if ev[0]&0x7f != x11EventPropertyNotify {
			continue
		}
		evWin := binary.LittleEndian.Uint32(ev[4:8])
		evAtom := binary.LittleEndian.Uint32(ev[8:12])
		evState := ev[16]
		if evWin != wid || evAtom != property || evState != x11PropertyNewValue {
			continue
		}
		_, _, chunk, err := c.readFullProperty(wid, property, llm.MaxImageSize+1-len(buf))
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			return buf, nil
		}
		buf = append(buf, chunk...)
		if len(buf) > llm.MaxImageSize {
			return nil, fmt.Errorf("image exceeds the %d MiB limit", llm.MaxImageSize>>20)
		}
	}
}

func pad4(n int) int {
	return (n + 3) &^ 3
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}
