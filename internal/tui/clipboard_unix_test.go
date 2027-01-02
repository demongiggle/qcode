//go:build unix && !darwin

package tui

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var (
	testPNGBytes  = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	testJPEGBytes = []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
)

type fakeWaylandConfig struct {
	managerIface string // "", "ext_data_control_manager_v1", or "zwlr_data_control_manager_v1"
	mimes        []string
	payload      []byte
	emptySelect  bool
}

func shortSocketPath(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "qcode-clip-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

func startFakeWaylandServer(t *testing.T, cfg fakeWaylandConfig) string {
	t.Helper()
	sockPath := shortSocketPath(t, "wl-0")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		rawConn, err := ln.Accept()
		if err != nil {
			return
		}
		defer rawConn.Close()
		conn, ok := rawConn.(*net.UnixConn)
		if !ok {
			return
		}

		var buf []byte
		var pendingFDs []int
		defer func() {
			for _, fd := range pendingFDs {
				_ = unix.Close(fd)
			}
		}()

		readReq := func() (uint32, uint16, []byte, []int, error) {
			var tmp [4096]byte
			var oob [256]byte
			for len(buf) < 8 {
				n, oobn, _, _, err := conn.ReadMsgUnix(tmp[:], oob[:])
				if oobn > 0 {
					msgs, _ := unix.ParseSocketControlMessage(oob[:oobn])
					for _, m := range msgs {
						if fds, err := unix.ParseUnixRights(&m); err == nil {
							pendingFDs = append(pendingFDs, fds...)
						}
					}
				}
				if n > 0 {
					buf = append(buf, tmp[:n]...)
				}
				if err != nil {
					return 0, 0, nil, nil, err
				}
			}
			objID := binary.NativeEndian.Uint32(buf[0:4])
			sizeAndOp := binary.NativeEndian.Uint32(buf[4:8])
			size := int(sizeAndOp >> 16)
			op := uint16(sizeAndOp & 0xffff)
			for len(buf) < size {
				n, oobn, _, _, err := conn.ReadMsgUnix(tmp[:], oob[:])
				if oobn > 0 {
					msgs, _ := unix.ParseSocketControlMessage(oob[:oobn])
					for _, m := range msgs {
						if fds, err := unix.ParseUnixRights(&m); err == nil {
							pendingFDs = append(pendingFDs, fds...)
						}
					}
				}
				if n > 0 {
					buf = append(buf, tmp[:n]...)
				}
				if err != nil {
					return 0, 0, nil, nil, err
				}
			}
			payload := make([]byte, size-8)
			copy(payload, buf[8:size])
			buf = buf[size:]
			fds := pendingFDs
			pendingFDs = nil
			return objID, op, payload, fds, nil
		}

		sendEv := func(objID uint32, op uint16, payload []byte) error {
			msg := make([]byte, 8+len(payload))
			binary.NativeEndian.PutUint32(msg[0:4], objID)
			binary.NativeEndian.PutUint32(msg[4:8], (uint32(len(msg))<<16)|uint32(op))
			copy(msg[8:], payload)
			return writeAll(conn, msg)
		}

		var registryID, mgrID, deviceID uint32
		const serverOfferID uint32 = 0xff000001

		for {
			objID, op, payload, fds, err := readReq()
			if err != nil {
				return
			}
			switch {
			case objID == wlDisplayID && op == wlDisplayGetRegOp:
				registryID = binary.NativeEndian.Uint32(payload[0:4])
				// Advertise wl_seat (name 1) and optional data-control manager (name 2).
				seatPayload := make([]byte, 4+len(encodeWlString("wl_seat"))+4)
				binary.NativeEndian.PutUint32(seatPayload[0:4], 1)
				s := encodeWlString("wl_seat")
				copy(seatPayload[4:], s)
				binary.NativeEndian.PutUint32(seatPayload[4+len(s):], 5)
				_ = sendEv(registryID, wlRegistryGlobalEv, seatPayload)
				if cfg.managerIface != "" {
					mStr := encodeWlString(cfg.managerIface)
					mgrPayload := make([]byte, 4+len(mStr)+4)
					binary.NativeEndian.PutUint32(mgrPayload[0:4], 2)
					copy(mgrPayload[4:], mStr)
					binary.NativeEndian.PutUint32(mgrPayload[4+len(mStr):], 1)
					_ = sendEv(registryID, wlRegistryGlobalEv, mgrPayload)
				}
			case objID == wlDisplayID && op == wlDisplaySyncOp:
				cbID := binary.NativeEndian.Uint32(payload[0:4])
				_ = sendEv(cbID, wlCallbackDoneEv, wlUint32(0))
			case objID == registryID && op == wlRegistryBindOp:
				name := binary.NativeEndian.Uint32(payload[0:4])
				_, consumed, ok := decodeWlString(payload[4:])
				if ok && len(payload) >= 4+consumed+8 {
					newID := binary.NativeEndian.Uint32(payload[4+consumed+4 : 4+consumed+8])
					if name == 2 {
						mgrID = newID
					}
				}
			case objID == mgrID && mgrID != 0 && op == wlDataControlGetDeviceOp:
				deviceID = binary.NativeEndian.Uint32(payload[0:4])
				if cfg.emptySelect {
					_ = sendEv(deviceID, wlDataControlSelectionEv, wlUint32(0))
				} else {
					_ = sendEv(deviceID, wlDataControlDataOfferEv, wlUint32(serverOfferID))
					for _, mime := range cfg.mimes {
						_ = sendEv(serverOfferID, wlDataControlOfferEv, encodeWlString(mime))
					}
					_ = sendEv(deviceID, wlDataControlSelectionEv, wlUint32(serverOfferID))
				}
			case objID == serverOfferID && op == wlDataControlReceiveOp:
				for _, fd := range fds {
					f := os.NewFile(uintptr(fd), "wl-pipe")
					if f != nil {
						_, _ = f.Write(cfg.payload)
						_ = f.Close()
					}
				}
			}
		}
	}()

	return sockPath
}

type fakeX11Config struct {
	owner      uint32
	targets    []string
	imageData  []byte
	incrChunks [][]byte
}

func startFakeX11Server(t *testing.T, cfg fakeX11Config) string {
	t.Helper()
	sockPath := shortSocketPath(t, "x11")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// Read connection setup header.
		var setupHdr [12]byte
		if _, err := io.ReadFull(conn, setupHdr[:]); err != nil {
			return
		}
		authNameLen := int(binary.LittleEndian.Uint16(setupHdr[6:8]))
		authDataLen := int(binary.LittleEndian.Uint16(setupHdr[8:10]))
		skip := make([]byte, pad4(authNameLen)+pad4(authDataLen))
		if _, err := io.ReadFull(conn, skip); err != nil {
			return
		}

		// Send minimal valid setup reply: 32 bytes fixed + 0 vendor + 0 formats + 40 bytes screen (0 depths).
		body := make([]byte, 32+40)
		binary.LittleEndian.PutUint32(body[4:8], 0x00400000)   // resource-id-base
		binary.LittleEndian.PutUint32(body[8:12], 0x001fffff)  // resource-id-mask
		body[20] = 1                                           // numRoots
		body[21] = 0                                           // numFormats
		binary.LittleEndian.PutUint32(body[32:36], 0x00000001) // root window
		var replyHdr [8]byte
		replyHdr[0] = 1 // Success
		binary.LittleEndian.PutUint16(replyHdr[2:4], 11)
		binary.LittleEndian.PutUint16(replyHdr[6:8], uint16(len(body)/4))
		if err := writeAll(conn, append(replyHdr[:], body...)); err != nil {
			return
		}

		atoms := map[string]uint32{}
		atomNames := map[uint32]string{}
		nextAtom := uint32(100)
		getAtom := func(name string) uint32 {
			if a, ok := atoms[name]; ok {
				return a
			}
			a := nextAtom
			nextAtom++
			atoms[name] = a
			atomNames[a] = name
			return a
		}

		type propVal struct {
			propType uint32
			format   uint8
			data     []byte
		}
		var currentProp *propVal
		incrIdx := -1
		var incrWin, incrAtom uint32
		var seq uint16

		sendPropNotify := func(win, prop uint32, state byte) {
			var ev [32]byte
			ev[0] = x11EventPropertyNotify
			binary.LittleEndian.PutUint16(ev[2:4], seq)
			binary.LittleEndian.PutUint32(ev[4:8], win)
			binary.LittleEndian.PutUint32(ev[8:12], prop)
			ev[16] = state
			_ = writeAll(conn, ev[:])
		}

		for {
			var reqHdr [4]byte
			if _, err := io.ReadFull(conn, reqHdr[:]); err != nil {
				return
			}
			seq++
			op := reqHdr[0]
			words := int(binary.LittleEndian.Uint16(reqHdr[2:4]))
			rest := make([]byte, (words-1)*4)
			if _, err := io.ReadFull(conn, rest); err != nil {
				return
			}

			switch op {
			case x11OpInternAtom:
				nameLen := int(binary.LittleEndian.Uint16(rest[0:2]))
				name := string(rest[4 : 4+nameLen])
				a := getAtom(name)
				var rep [32]byte
				rep[0] = 1
				binary.LittleEndian.PutUint16(rep[2:4], seq)
				binary.LittleEndian.PutUint32(rep[8:12], a)
				_ = writeAll(conn, rep[:])

			case x11OpGetSelectionOwner:
				var rep [32]byte
				rep[0] = 1
				binary.LittleEndian.PutUint16(rep[2:4], seq)
				binary.LittleEndian.PutUint32(rep[8:12], cfg.owner)
				_ = writeAll(conn, rep[:])

			case x11OpCreateWindow:
				// No reply.

			case x11OpConvertSelection:
				wid := binary.LittleEndian.Uint32(rest[0:4])
				sel := binary.LittleEndian.Uint32(rest[4:8])
				target := binary.LittleEndian.Uint32(rest[8:12])
				prop := binary.LittleEndian.Uint32(rest[12:16])

				targetName := atomNames[target]
				replyProp := prop
				if targetName == "TARGETS" {
					var b []byte
					for _, tname := range cfg.targets {
						var tmp [4]byte
						binary.LittleEndian.PutUint32(tmp[:], getAtom(tname))
						b = append(b, tmp[:]...)
					}
					currentProp = &propVal{propType: 4, format: 32, data: b}
				} else if len(cfg.incrChunks) > 0 {
					var sizeHint [4]byte
					binary.LittleEndian.PutUint32(sizeHint[:], 1024)
					currentProp = &propVal{propType: getAtom("INCR"), format: 32, data: sizeHint[:]}
					incrIdx = 0
					incrWin = wid
					incrAtom = prop
				} else if len(cfg.imageData) > 0 {
					currentProp = &propVal{propType: target, format: 8, data: cfg.imageData}
				} else {
					replyProp = 0
				}

				var ev [32]byte
				ev[0] = x11EventSelectionNotify | 0x80 // SendEvent bit set like real X11
				binary.LittleEndian.PutUint16(ev[2:4], seq)
				binary.LittleEndian.PutUint32(ev[8:12], wid)
				binary.LittleEndian.PutUint32(ev[12:16], sel)
				binary.LittleEndian.PutUint32(ev[16:20], target)
				binary.LittleEndian.PutUint32(ev[20:24], replyProp)
				_ = writeAll(conn, ev[:])

			case x11OpGetProperty:
				longOffset := int(binary.LittleEndian.Uint32(rest[12:16]))
				longLen := int(binary.LittleEndian.Uint32(rest[16:20]))
				var rep [32]byte
				rep[0] = 1
				binary.LittleEndian.PutUint16(rep[2:4], seq)
				var extra []byte
				if currentProp != nil {
					byteOff := longOffset * 4
					maxBytes := longLen * 4
					var slice []byte
					if byteOff < len(currentProp.data) {
						slice = currentProp.data[byteOff:]
						if len(slice) > maxBytes {
							slice = slice[:maxBytes]
						}
					}
					bytesAfter := 0
					if byteOff+len(slice) < len(currentProp.data) {
						bytesAfter = len(currentProp.data) - (byteOff + len(slice))
					}
					rep[1] = currentProp.format
					binary.LittleEndian.PutUint32(rep[8:12], currentProp.propType)
					binary.LittleEndian.PutUint32(rep[12:16], uint32(bytesAfter))
					if currentProp.format > 0 {
						binary.LittleEndian.PutUint32(rep[16:20], uint32(len(slice)/(int(currentProp.format)/8)))
					}
					padded := make([]byte, pad4(len(slice)))
					copy(padded, slice)
					binary.LittleEndian.PutUint32(rep[4:8], uint32(len(padded)/4))
					extra = padded
				}
				_ = writeAll(conn, append(rep[:], extra...))

			case x11OpDeleteProperty:
				currentProp = nil
				if incrIdx >= 0 {
					if incrIdx < len(cfg.incrChunks) {
						currentProp = &propVal{propType: getAtom("image/png"), format: 8, data: cfg.incrChunks[incrIdx]}
						incrIdx++
						sendPropNotify(incrWin, incrAtom, x11PropertyNewValue)
					} else {
						currentProp = &propVal{propType: getAtom("image/png"), format: 8, data: nil}
						incrIdx = -1
						sendPropNotify(incrWin, incrAtom, x11PropertyNewValue)
					}
				}
			}
		}
	}()

	return sockPath
}

func TestNativeWaylandClipboardImage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	t.Run("ext_data_control_manager_v1 PNG without wl-paste", func(t *testing.T) {
		sock := startFakeWaylandServer(t, fakeWaylandConfig{
			managerIface: "ext_data_control_manager_v1",
			mimes:        []string{"text/plain", "image/png"},
			payload:      testPNGBytes,
		})
		t.Setenv("PATH", t.TempDir())
		t.Setenv("WAYLAND_DISPLAY", sock)
		t.Setenv("DISPLAY", "")

		img, err := unixClipboardImage(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if img.MediaType != "image/png" || !bytes.Equal(img.Data, testPNGBytes) {
			t.Fatalf("unexpected image: type=%q len=%d", img.MediaType, len(img.Data))
		}
	})

	t.Run("zwlr_data_control_manager_v1 JPEG", func(t *testing.T) {
		sock := startFakeWaylandServer(t, fakeWaylandConfig{
			managerIface: "zwlr_data_control_manager_v1",
			mimes:        []string{"image/jpeg"},
			payload:      testJPEGBytes,
		})
		img, err := waylandClipboardImage(ctx, sock)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if img.MediaType != "image/jpeg" || !bytes.Equal(img.Data, testJPEGBytes) {
			t.Fatalf("unexpected image: type=%q len=%d", img.MediaType, len(img.Data))
		}
	})

	t.Run("empty or text-only selection returns errNoClipboardImage", func(t *testing.T) {
		emptySock := startFakeWaylandServer(t, fakeWaylandConfig{
			managerIface: "ext_data_control_manager_v1",
			emptySelect:  true,
		})
		if _, err := waylandClipboardImage(ctx, emptySock); !errors.Is(err, errNoClipboardImage) {
			t.Fatalf("expected errNoClipboardImage, got %v", err)
		}

		textSock := startFakeWaylandServer(t, fakeWaylandConfig{
			managerIface: "ext_data_control_manager_v1",
			mimes:        []string{"text/plain;charset=utf-8"},
		})
		if _, err := waylandClipboardImage(ctx, textSock); !errors.Is(err, errNoClipboardImage) {
			t.Fatalf("expected errNoClipboardImage for text-only, got %v", err)
		}
	})
}

func TestNativeX11ClipboardImage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	t.Run("direct PNG transfer without xclip", func(t *testing.T) {
		sock := startFakeX11Server(t, fakeX11Config{
			owner:     0x1234,
			targets:   []string{"UTF8_STRING", "image/png"},
			imageData: testPNGBytes,
		})
		t.Setenv("PATH", t.TempDir())
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("DISPLAY", sock)
		t.Setenv("XAUTHORITY", filepath.Join(t.TempDir(), "missing"))

		img, err := unixClipboardImage(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if img.MediaType != "image/png" || !bytes.Equal(img.Data, testPNGBytes) {
			t.Fatalf("unexpected image: type=%q len=%d", img.MediaType, len(img.Data))
		}
	})

	t.Run("INCR chunked transfer", func(t *testing.T) {
		sock := startFakeX11Server(t, fakeX11Config{
			owner:      0x1234,
			targets:    []string{"image/png"},
			incrChunks: [][]byte{testPNGBytes[:6], testPNGBytes[6:]},
		})
		t.Setenv("XAUTHORITY", filepath.Join(t.TempDir(), "missing"))

		img, err := x11ClipboardImage(ctx, sock)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if img.MediaType != "image/png" || !bytes.Equal(img.Data, testPNGBytes) {
			t.Fatalf("unexpected image: type=%q len=%d", img.MediaType, len(img.Data))
		}
	})

	t.Run("no owner or text-only targets returns errNoClipboardImage", func(t *testing.T) {
		t.Setenv("XAUTHORITY", filepath.Join(t.TempDir(), "missing"))

		noOwnerSock := startFakeX11Server(t, fakeX11Config{owner: 0})
		if _, err := x11ClipboardImage(ctx, noOwnerSock); !errors.Is(err, errNoClipboardImage) {
			t.Fatalf("expected errNoClipboardImage for owner=0, got %v", err)
		}

		textSock := startFakeX11Server(t, fakeX11Config{
			owner:   0x1234,
			targets: []string{"UTF8_STRING", "STRING"},
		})
		if _, err := x11ClipboardImage(ctx, textSock); !errors.Is(err, errNoClipboardImage) {
			t.Fatalf("expected errNoClipboardImage for text-only, got %v", err)
		}
	})
}

func TestUnixClipboardFallbackChain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	t.Run("Wayland without data-control falls back to native X11", func(t *testing.T) {
		wlSock := startFakeWaylandServer(t, fakeWaylandConfig{
			managerIface: "", // compositor lacks data-control (e.g. GNOME < 48)
		})
		x11Sock := startFakeX11Server(t, fakeX11Config{
			owner:     0x1234,
			targets:   []string{"image/jpeg"},
			imageData: testJPEGBytes,
		})
		t.Setenv("PATH", t.TempDir())
		t.Setenv("WAYLAND_DISPLAY", wlSock)
		t.Setenv("DISPLAY", x11Sock)
		t.Setenv("XAUTHORITY", filepath.Join(t.TempDir(), "missing"))

		img, err := unixClipboardImage(ctx)
		if err != nil {
			t.Fatalf("expected X11 fallback to succeed, got %v", err)
		}
		if img.MediaType != "image/jpeg" {
			t.Fatalf("expected image/jpeg, got %q", img.MediaType)
		}
	})

	t.Run("X11 socket failure falls back to xclip", func(t *testing.T) {
		bin := t.TempDir()
		script := "#!/bin/sh\nif [ \"$5\" = \"TARGETS\" ]; then printf 'image/png\\n'; else printf '\\211PNG\\r\\n\\032\\n'; fi\n"
		if err := os.WriteFile(filepath.Join(bin, "xclip"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("DISPLAY", ":999")

		img, err := unixClipboardImage(ctx)
		if err != nil {
			t.Fatalf("expected xclip fallback to succeed, got %v", err)
		}
		if img.MediaType != "image/png" {
			t.Fatalf("expected image/png, got %q", img.MediaType)
		}
	})

	t.Run("WSL falls back to powershell.exe when Wayland has no image", func(t *testing.T) {
		wlSock := startFakeWaylandServer(t, fakeWaylandConfig{
			managerIface: "ext_data_control_manager_v1",
			emptySelect:  true,
		})
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "powershell.exe"), []byte("#!/bin/sh\nprintf '\\211PNG\\r\\n\\032\\n'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		t.Setenv("WAYLAND_DISPLAY", wlSock)
		t.Setenv("DISPLAY", "")
		t.Setenv("WSL_DISTRO_NAME", "Ubuntu")

		img, err := unixClipboardImage(ctx)
		if err != nil {
			t.Fatalf("expected WSL powershell.exe fallback to succeed, got %v", err)
		}
		if img.MediaType != "image/png" {
			t.Fatalf("expected image/png, got %q", img.MediaType)
		}
	})
}

func TestParseX11DisplayAndAuthority(t *testing.T) {
	target, err := parseX11Display(":0.1")
	if err != nil || target.network != "unix" || target.displayNum != "0" || target.screen != 1 {
		t.Fatalf("unexpected parse for :0.1: %+v, %v", target, err)
	}
	target, err = parseX11Display("127.0.0.1:10.0")
	if err != nil || target.network != "tcp" || target.addrs[0] != "127.0.0.1:6010" {
		t.Fatalf("unexpected parse for TCP display: %+v, %v", target, err)
	}

	// Build a minimal .Xauthority buffer with a FamilyWild entry for display "0".
	var raw bytes.Buffer
	writeField := func(s string) {
		_ = binary.Write(&raw, binary.BigEndian, uint16(len(s)))
		raw.WriteString(s)
	}
	_ = binary.Write(&raw, binary.BigEndian, x11AuthFamilyWild)
	writeField("")
	writeField("0")
	writeField("MIT-MAGIC-COOKIE-1")
	writeField("0123456789abcdef")

	name, data := matchXAuthority(raw.Bytes(), "", "0")
	if string(name) != "MIT-MAGIC-COOKIE-1" || string(data) != "0123456789abcdef" {
		t.Fatalf("unexpected auth match: %q / %q", name, data)
	}
}

func TestClipboardErrorClassificationWSLAndWaylandHelpers(t *testing.T) {
	// isClipboardBackendError classification
	for _, positive := range []string{
		"Failed to connect to a Wayland display",
		"Error: Can't open display: :0",
		"cannot open display",
		"compositor doesn't support wlr-data-control",
		"WAYLAND_DISPLAY not set",
		"connect: connection refused",
	} {
		if !isClipboardBackendError(positive) {
			t.Fatalf("isClipboardBackendError(%q) = false, want true", positive)
		}
	}
	for _, negative := range []string{"", "   ", "No selection", "target image/png not available"} {
		if isClipboardBackendError(negative) {
			t.Fatalf("isClipboardBackendError(%q) = true, want false", negative)
		}
	}

	// isWSL respects WSL environment markers
	t.Run("isWSL env", func(t *testing.T) {
		t.Setenv("WSL_DISTRO_NAME", "Ubuntu")
		if !isWSL() {
			t.Fatal("isWSL() = false with WSL_DISTRO_NAME set")
		}
	})

	// closeReceivedFDs closes unix SCM_RIGHTS file descriptors safely
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	rFD := int(r.Fd())
	dupFD, err := unix.Dup(rFD)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	oob := unix.UnixRights(dupFD)
	closeReceivedFDs(oob)
	if err := unix.Close(dupFD); !errors.Is(err, unix.EBADF) {
		t.Fatalf("expected dupFD to already be closed by closeReceivedFDs, got err = %v", err)
	}

	// checkWlDisplayError decodes wl_display.error events and ignores other opcodes
	if err := checkWlDisplayError(wlMsg{objID: 2, opcode: wlDisplayErrorEv}); err != nil {
		t.Fatalf("non-display object returned error: %v", err)
	}
	if err := checkWlDisplayError(wlMsg{objID: wlDisplayID, opcode: wlDisplayErrorEv, payload: []byte{1, 2, 3}}); err == nil {
		t.Fatal("short wl_display.error payload returned nil")
	}
	payload := append(append(wlUint32(7), wlUint32(2)...), encodeWlString("invalid object")...)
	err = checkWlDisplayError(wlMsg{objID: wlDisplayID, opcode: wlDisplayErrorEv, payload: payload})
	if err == nil || err.Error() != "Wayland error on object 7 (code 2): invalid object" {
		t.Fatalf("checkWlDisplayError = %v", err)
	}
}
