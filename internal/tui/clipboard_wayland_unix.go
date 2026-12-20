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
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"qcode/internal/llm"
)

const (
	wlDisplayID        uint32 = 1
	wlDisplaySyncOp    uint16 = 0
	wlDisplayGetRegOp  uint16 = 1
	wlDisplayErrorEv   uint16 = 0
	wlRegistryBindOp   uint16 = 0
	wlRegistryGlobalEv uint16 = 0
	wlCallbackDoneEv   uint16 = 0

	// Both ext_data_control_manager_v1 and zwlr_data_control_manager_v1
	// share identical opcodes for get_data_device, data_offer, selection,
	// offer, and receive.
	wlDataControlGetDeviceOp uint16 = 1
	wlDataControlDataOfferEv uint16 = 0
	wlDataControlSelectionEv uint16 = 1
	wlDataControlOfferEv     uint16 = 0
	wlDataControlReceiveOp   uint16 = 0

	wlMaxMessageSize = 64 * 1024
)

type wlGlobal struct {
	name    uint32
	version uint32
}

type wlConn struct {
	conn *net.UnixConn
	buf  []byte
}

type wlMsg struct {
	objID   uint32
	opcode  uint16
	payload []byte
}

func waylandSocketPath(display string) (string, error) {
	if display == "" {
		return "", errors.New("WAYLAND_DISPLAY is not set")
	}
	if filepath.IsAbs(display) {
		return display, nil
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		return "", errors.New("XDG_RUNTIME_DIR is not set")
	}
	return filepath.Join(runtimeDir, display), nil
}

func waylandClipboardImage(ctx context.Context, display string) (llm.Image, error) {
	sockPath, err := waylandSocketPath(display)
	if err != nil {
		return llm.Image{}, err
	}
	var dialer net.Dialer
	rawConn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return llm.Image{}, err
	}
	unixConn, ok := rawConn.(*net.UnixConn)
	if !ok {
		rawConn.Close()
		return llm.Image{}, errors.New("unexpected Wayland connection type")
	}
	defer unixConn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = unixConn.SetDeadline(deadline)
	}
	stopConn := context.AfterFunc(ctx, func() {
		_ = unixConn.SetDeadline(time.Now())
		_ = unixConn.Close()
	})
	defer stopConn()

	wc := &wlConn{conn: unixConn}
	nextID := uint32(2)
	allocID := func() uint32 {
		id := nextID
		nextID++
		return id
	}

	// 1. Discover wl_seat and a data-control manager from wl_registry.
	registryID := allocID()
	syncID := allocID()
	if err := wc.send(wlDisplayID, wlDisplayGetRegOp, wlUint32(registryID), nil); err != nil {
		return llm.Image{}, err
	}
	if err := wc.send(wlDisplayID, wlDisplaySyncOp, wlUint32(syncID), nil); err != nil {
		return llm.Image{}, err
	}

	var seat, extMgr, wlrMgr *wlGlobal
	for {
		msg, err := wc.readMsg()
		if err != nil {
			return llm.Image{}, err
		}
		if err := checkWlDisplayError(msg); err != nil {
			return llm.Image{}, err
		}
		if msg.objID == registryID && msg.opcode == wlRegistryGlobalEv {
			name, iface, version, ok := parseWlRegistryGlobal(msg.payload)
			if !ok {
				continue
			}
			switch iface {
			case "wl_seat":
				if seat == nil {
					seat = &wlGlobal{name: name, version: version}
				}
			case "ext_data_control_manager_v1":
				if extMgr == nil {
					extMgr = &wlGlobal{name: name, version: version}
				}
			case "zwlr_data_control_manager_v1":
				if wlrMgr == nil {
					wlrMgr = &wlGlobal{name: name, version: version}
				}
			}
		} else if msg.objID == syncID && msg.opcode == wlCallbackDoneEv {
			break
		}
	}

	var mgr *wlGlobal
	var mgrIface string
	switch {
	case extMgr != nil:
		mgr = extMgr
		mgrIface = "ext_data_control_manager_v1"
	case wlrMgr != nil:
		mgr = wlrMgr
		mgrIface = "zwlr_data_control_manager_v1"
	default:
		return llm.Image{}, errors.New("Wayland compositor does not advertise data-control protocol")
	}
	if seat == nil {
		return llm.Image{}, errors.New("Wayland compositor did not advertise wl_seat")
	}

	// 2. Bind wl_seat and the data-control manager, then request the data device.
	seatID := allocID()
	mgrID := allocID()
	deviceID := allocID()
	syncID = allocID()

	if err := wc.send(registryID, wlRegistryBindOp, wlBindPayload(seat.name, "wl_seat", 1, seatID), nil); err != nil {
		return llm.Image{}, err
	}
	if err := wc.send(registryID, wlRegistryBindOp, wlBindPayload(mgr.name, mgrIface, 1, mgrID), nil); err != nil {
		return llm.Image{}, err
	}
	var getDevicePayload [8]byte
	binary.NativeEndian.PutUint32(getDevicePayload[0:4], deviceID)
	binary.NativeEndian.PutUint32(getDevicePayload[4:8], seatID)
	if err := wc.send(mgrID, wlDataControlGetDeviceOp, getDevicePayload[:], nil); err != nil {
		return llm.Image{}, err
	}
	if err := wc.send(wlDisplayID, wlDisplaySyncOp, wlUint32(syncID), nil); err != nil {
		return llm.Image{}, err
	}

	// 3. Collect offered MIME types and find the active clipboard selection.
	offers := make(map[uint32][]string)
	var selectionOffer uint32
	for {
		msg, err := wc.readMsg()
		if err != nil {
			return llm.Image{}, err
		}
		if err := checkWlDisplayError(msg); err != nil {
			return llm.Image{}, err
		}
		if msg.objID == deviceID {
			switch msg.opcode {
			case wlDataControlDataOfferEv:
				if len(msg.payload) >= 4 {
					offerID := binary.NativeEndian.Uint32(msg.payload[0:4])
					offers[offerID] = nil
				}
			case wlDataControlSelectionEv:
				if len(msg.payload) >= 4 {
					selectionOffer = binary.NativeEndian.Uint32(msg.payload[0:4])
				}
			}
		} else if msg.objID == syncID && msg.opcode == wlCallbackDoneEv {
			break
		} else if _, known := offers[msg.objID]; known && msg.opcode == wlDataControlOfferEv {
			if mime, _, ok := decodeWlString(msg.payload); ok {
				offers[msg.objID] = append(offers[msg.objID], mime)
			}
		}
	}

	if selectionOffer == 0 {
		return llm.Image{}, errNoClipboardImage
	}
	mime := selectImageMIME(offers[selectionOffer])
	if mime == "" {
		return llm.Image{}, errNoClipboardImage
	}

	// 4. Ask the compositor/owner to stream the selected MIME type into a pipe.
	pipeRead, pipeWrite, err := os.Pipe()
	if err != nil {
		return llm.Image{}, err
	}
	defer pipeRead.Close()

	if err := wc.send(selectionOffer, wlDataControlReceiveOp, encodeWlString(mime), unix.UnixRights(int(pipeWrite.Fd()))); err != nil {
		pipeWrite.Close()
		return llm.Image{}, err
	}
	// Close our copy of the write end so pipeRead sees EOF when the owner closes its copy.
	pipeWrite.Close()

	// Send a sync so the compositor flushes the receive request promptly.
	flushSyncID := allocID()
	_ = wc.send(wlDisplayID, wlDisplaySyncOp, wlUint32(flushSyncID), nil)

	if deadline, ok := ctx.Deadline(); ok {
		_ = pipeRead.SetReadDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() {
		_ = pipeRead.SetReadDeadline(time.Now())
		_ = pipeRead.Close()
	})
	defer stop()

	data, err := io.ReadAll(io.LimitReader(pipeRead, llm.MaxImageSize+1))
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return llm.Image{}, errors.New("clipboard read timed out")
		}
		return llm.Image{}, err
	}
	if len(data) == 0 {
		return llm.Image{}, errNoClipboardImage
	}
	return llm.ReadImage(bytes.NewReader(data))
}

func (c *wlConn) send(objID uint32, opcode uint16, payload []byte, oob []byte) error {
	size := 8 + len(payload)
	if size > wlMaxMessageSize || size%4 != 0 {
		return fmt.Errorf("invalid Wayland message size %d", size)
	}
	msg := make([]byte, size)
	binary.NativeEndian.PutUint32(msg[0:4], objID)
	binary.NativeEndian.PutUint32(msg[4:8], (uint32(size)<<16)|uint32(opcode))
	copy(msg[8:], payload)
	if len(oob) > 0 {
		n, oobn, err := c.conn.WriteMsgUnix(msg, oob, nil)
		if err != nil {
			return err
		}
		if n != len(msg) || oobn != len(oob) {
			return io.ErrShortWrite
		}
		return nil
	}
	for len(msg) > 0 {
		n, err := c.conn.Write(msg)
		if err != nil {
			return err
		}
		msg = msg[n:]
	}
	return nil
}

func (c *wlConn) readMsg() (wlMsg, error) {
	if err := c.fill(8); err != nil {
		return wlMsg{}, err
	}
	objID := binary.NativeEndian.Uint32(c.buf[0:4])
	sizeAndOp := binary.NativeEndian.Uint32(c.buf[4:8])
	size := int(sizeAndOp >> 16)
	opcode := uint16(sizeAndOp & 0xffff)
	if size < 8 || size > wlMaxMessageSize || size%4 != 0 {
		return wlMsg{}, fmt.Errorf("invalid Wayland event size %d", size)
	}
	if err := c.fill(size); err != nil {
		return wlMsg{}, err
	}
	payload := make([]byte, size-8)
	copy(payload, c.buf[8:size])
	c.buf = c.buf[size:]
	return wlMsg{objID: objID, opcode: opcode, payload: payload}, nil
}

func (c *wlConn) fill(want int) error {
	var tmp [4096]byte
	var oob [256]byte
	for len(c.buf) < want {
		n, oobn, _, _, err := c.conn.ReadMsgUnix(tmp[:], oob[:])
		if oobn > 0 {
			closeReceivedFDs(oob[:oobn])
		}
		if n > 0 {
			c.buf = append(c.buf, tmp[:n]...)
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

func closeReceivedFDs(oob []byte) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return
	}
	for _, m := range msgs {
		fds, err := unix.ParseUnixRights(&m)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
	}
}

func checkWlDisplayError(msg wlMsg) error {
	if msg.objID != wlDisplayID || msg.opcode != wlDisplayErrorEv {
		return nil
	}
	if len(msg.payload) < 12 {
		return errors.New("Wayland display error")
	}
	target := binary.NativeEndian.Uint32(msg.payload[0:4])
	code := binary.NativeEndian.Uint32(msg.payload[4:8])
	text, _, _ := decodeWlString(msg.payload[8:])
	return fmt.Errorf("Wayland error on object %d (code %d): %s", target, code, text)
}

func wlUint32(v uint32) []byte {
	var b [4]byte
	binary.NativeEndian.PutUint32(b[:], v)
	return b[:]
}

func encodeWlString(s string) []byte {
	n := len(s) + 1
	padded := (n + 3) &^ 3
	out := make([]byte, 4+padded)
	binary.NativeEndian.PutUint32(out[0:4], uint32(n))
	copy(out[4:], s)
	return out
}

func decodeWlString(b []byte) (string, int, bool) {
	if len(b) < 4 {
		return "", 0, false
	}
	n := int(binary.NativeEndian.Uint32(b[0:4]))
	if n == 0 {
		return "", 4, true
	}
	padded := (n + 3) &^ 3
	if len(b) < 4+padded {
		return "", 0, false
	}
	raw := b[4 : 4+n]
	return strings.TrimSuffix(string(raw), "\x00"), 4 + padded, true
}

func wlBindPayload(name uint32, iface string, version uint32, newID uint32) []byte {
	ifaceBytes := encodeWlString(iface)
	out := make([]byte, 4+len(ifaceBytes)+8)
	binary.NativeEndian.PutUint32(out[0:4], name)
	copy(out[4:], ifaceBytes)
	off := 4 + len(ifaceBytes)
	binary.NativeEndian.PutUint32(out[off:off+4], version)
	binary.NativeEndian.PutUint32(out[off+4:off+8], newID)
	return out
}

func parseWlRegistryGlobal(payload []byte) (uint32, string, uint32, bool) {
	if len(payload) < 8 {
		return 0, "", 0, false
	}
	name := binary.NativeEndian.Uint32(payload[0:4])
	iface, consumed, ok := decodeWlString(payload[4:])
	if !ok || len(payload) < 4+consumed+4 {
		return 0, "", 0, false
	}
	version := binary.NativeEndian.Uint32(payload[4+consumed : 4+consumed+4])
	return name, iface, version, true
}
