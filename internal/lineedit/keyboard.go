package lineedit

import (
	"strconv"
	"unicode/utf8"
)

// Kitty keyboard protocol and xterm modifyOtherKeys modifier bitmask flags.
// Wire modifier parameters encode 1 + bitmask.
const (
	modShift    = 1 << 0 // 1
	modAlt      = 1 << 1 // 2
	modCtrl     = 1 << 2 // 4
	modSuper    = 1 << 3 // 8
	modHyper    = 1 << 4 // 16
	modMeta     = 1 << 5 // 32
	modCapsLock = 1 << 6 // 64
	modNumLock  = 1 << 7 // 128

	modLockMask = modCapsLock | modNumLock
)

// EnhancedKeyKind describes the normalized meaning of an enhanced keyboard
// protocol sequence (Kitty CSI-u, xterm modifyOtherKeys CSI-27, or functional
// CSI keys carrying Kitty lock bits or event types).
type EnhancedKeyKind int

const (
	// EnhancedNone indicates the input does not start with an enhanced sequence
	// that requires normalization.
	EnhancedNone EnhancedKeyKind = iota
	// EnhancedBytes provides the canonical legacy byte sequence for the key.
	EnhancedBytes
	// EnhancedEscape represents a disambiguated standalone Escape keypress.
	EnhancedEscape
	// EnhancedIgnore represents a key-release event, standalone modifier key,
	// or unsupported enhanced key sequence that should be consumed silently.
	EnhancedIgnore
)

// EnhancedKey is the decoded result of ParseEnhancedKey.
type EnhancedKey struct {
	Kind     EnhancedKeyKind
	Bytes    []byte
	Consumed int
}

// ParseEnhancedKey decodes a complete enhanced keyboard protocol sequence at
// the start of b into a canonical legacy representation.
//
// Supported formats:
//   - Kitty CSI-u: ESC [ codepoint[:shifted[:base]] [; mod[:event]] [; text] u
//   - Modified Enter tilde variant: ESC [ 13 [; mod[:event]] ~
//   - xterm modifyOtherKeys: ESC [ 27 ; mod ; codepoint (~|u)
//   - Functional CSI keys carrying Kitty lock bits (CapsLock/NumLock) or event
//     types: ESC [ 1 ; mod[:event] (A|B|C|D|H|F) and
//     ESC [ (1|3|4|5|6|7|8) ; mod[:event] ~
//
// Already-canonical CSI sequences (such as plain ESC[A, ESC[5~, ESC[5;5~,
// ESC[1;3D) return EnhancedNone so callers can safely re-route decoded Bytes
// without looping.
func ParseEnhancedKey(b []byte) (EnhancedKey, bool) {
	csiLen := CompleteCSILength(b)
	if csiLen == 0 {
		return EnhancedKey{}, false
	}
	final := b[csiLen-1]
	params := b[2 : csiLen-1]

	switch final {
	case 'u':
		if decoded, ok := parseModifyOtherKeys(params, csiLen); ok {
			return decoded, true
		}
		return parseKittyCSIu(params, csiLen)
	case '~':
		if decoded, ok := parseModifyOtherKeys(params, csiLen); ok {
			return decoded, true
		}
		if decoded, ok := parseModifiedEnterTilde(params, csiLen); ok {
			return decoded, true
		}
		return parseFunctionalTilde(params, csiLen)
	case 'A', 'B', 'C', 'D', 'H', 'F':
		return parseFunctionalCursor(params, final, csiLen)
	default:
		return EnhancedKey{}, false
	}
}

// CompleteCSILength returns the byte length of a complete CSI sequence at the
// start of b, or 0 if b does not begin with a complete CSI sequence.
func CompleteCSILength(b []byte) int {
	if len(b) < 3 || b[0] != keyEscape || b[1] != '[' {
		return 0
	}
	limit := len(b)
	if limit > 64 {
		limit = 64
	}
	for i := 2; i < limit; i++ {
		c := b[i]
		if c >= 0x40 && c <= 0x7e {
			return i + 1
		}
		if c < 0x20 || c > 0x3f {
			return 0
		}
	}
	return 0
}

// IsIncompleteCSI reports whether b is a strict prefix of a CSI sequence
// (ESC [ followed by zero or more CSI parameter/intermediate bytes and no
// terminating final byte yet).
func IsIncompleteCSI(b []byte) bool {
	if len(b) < 2 || len(b) >= 64 || b[0] != keyEscape || b[1] != '[' {
		return false
	}
	for i := 2; i < len(b); i++ {
		c := b[i]
		if c < 0x20 || c > 0x3f {
			return false
		}
	}
	return true
}

func parseModifyOtherKeys(params []byte, csiLen int) (EnhancedKey, bool) {
	// Format: 27 ; mod[:event] ; codepoint
	p1, rest, ok := splitSemi(params)
	if !ok || string(p1) != "27" {
		return EnhancedKey{}, false
	}
	p2, p3, ok := splitSemi(rest)
	if !ok || len(p3) == 0 {
		return EnhancedKey{}, false
	}
	// Reject extra semicolon fields.
	if _, _, extra := splitSemi(p3); extra {
		return EnhancedKey{}, false
	}
	modVal, eventType, ok := parseModAndEvent(p2)
	if !ok {
		return EnhancedKey{}, false
	}
	cp, ok := parseUint(p3)
	if !ok {
		return EnhancedKey{}, false
	}
	return decodeEnhancedCodepoint(rune(cp), 0, 0, modVal, eventType, csiLen), true
}

func parseModifiedEnterTilde(params []byte, csiLen int) (EnhancedKey, bool) {
	// Format: 13 [; mod[:event]] ~
	p1, rest, hasSemi := splitSemi(params)
	if string(p1) != "13" {
		return EnhancedKey{}, false
	}
	modVal := 1
	eventType := 0
	if hasSemi {
		if _, _, extra := splitSemi(rest); extra {
			return EnhancedKey{}, false
		}
		var ok bool
		modVal, eventType, ok = parseModAndEvent(rest)
		if !ok {
			return EnhancedKey{}, false
		}
	}
	return decodeEnhancedCodepoint(13, 0, 0, modVal, eventType, csiLen), true
}

func parseKittyCSIu(params []byte, csiLen int) (EnhancedKey, bool) {
	// Format: codepoint[:shifted[:base]] [; mod[:event]] [; text...] u
	if len(params) == 0 {
		return EnhancedKey{}, false
	}
	p1, rest, hasSemi := splitSemi(params)
	cp, shifted, baseLayout, ok := parseKeySubparams(p1)
	if !ok {
		return EnhancedKey{}, false
	}
	modVal := 1
	eventType := 0
	if hasSemi {
		p2, _, _ := splitSemi(rest)
		if len(p2) > 0 {
			modVal, eventType, ok = parseModAndEvent(p2)
			if !ok {
				return EnhancedKey{}, false
			}
		}
	}
	return decodeEnhancedCodepoint(cp, shifted, baseLayout, modVal, eventType, csiLen), true
}

func parseFunctionalCursor(params []byte, final byte, csiLen int) (EnhancedKey, bool) {
	// Format: 1 ; mod[:event] (A|B|C|D|H|F)
	p1, p2, ok := splitSemi(params)
	if !ok || string(p1) != "1" {
		return EnhancedKey{}, false
	}
	if _, _, extra := splitSemi(p2); extra {
		return EnhancedKey{}, false
	}
	modVal, eventType, ok := parseModAndEvent(p2)
	if !ok {
		return EnhancedKey{}, false
	}
	if eventType == 3 {
		return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}, true
	}
	rawBits := modVal - 1
	mods := rawBits &^ modLockMask
	needsNorm := eventType != 0 || (rawBits&modLockMask) != 0 || mods == 0
	if !needsNorm {
		return EnhancedKey{}, false
	}
	if mods == 0 {
		return EnhancedKey{
			Kind:     EnhancedBytes,
			Bytes:    []byte{keyEscape, '[', final},
			Consumed: csiLen,
		}, true
	}
	return EnhancedKey{
		Kind:     EnhancedBytes,
		Bytes:    formatCSIModFinal('1', mods+1, final),
		Consumed: csiLen,
	}, true
}

func parseFunctionalTilde(params []byte, csiLen int) (EnhancedKey, bool) {
	// Format: (1|3|4|5|6|7|8) ; mod[:event] ~
	p1, p2, ok := splitSemi(params)
	if !ok || len(p1) != 1 {
		return EnhancedKey{}, false
	}
	num := p1[0]
	switch num {
	case '1', '3', '4', '5', '6', '7', '8':
	default:
		return EnhancedKey{}, false
	}
	if _, _, extra := splitSemi(p2); extra {
		return EnhancedKey{}, false
	}
	modVal, eventType, ok := parseModAndEvent(p2)
	if !ok {
		return EnhancedKey{}, false
	}
	if eventType == 3 {
		return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}, true
	}
	rawBits := modVal - 1
	mods := rawBits &^ modLockMask
	needsNorm := eventType != 0 || (rawBits&modLockMask) != 0 || mods == 0
	if !needsNorm {
		return EnhancedKey{}, false
	}
	if mods == 0 {
		return EnhancedKey{
			Kind:     EnhancedBytes,
			Bytes:    []byte{keyEscape, '[', num, '~'},
			Consumed: csiLen,
		}, true
	}
	return EnhancedKey{
		Kind:     EnhancedBytes,
		Bytes:    formatCSIModFinal(num, mods+1, '~'),
		Consumed: csiLen,
	}, true
}

func decodeEnhancedCodepoint(cp, shifted, baseLayout rune, modVal, eventType, csiLen int) EnhancedKey {
	if eventType == 3 {
		return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
	}
	mods := (modVal - 1) &^ modLockMask

	// Standalone Escape key (Kitty CSI 27 u / xterm CSI 27;1;27~).
	if cp == keyEscape {
		if mods == 0 {
			return EnhancedKey{Kind: EnhancedEscape, Consumed: csiLen}
		}
		return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
	}

	// Enter and keypad Enter: unmodified submits (\r), modified inserts newline (\n).
	if cp == '\r' || cp == 57414 {
		if mods == 0 {
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'\r'}, Consumed: csiLen}
		}
		return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'\n'}, Consumed: csiLen}
	}

	// Tab.
	if cp == '\t' {
		switch mods {
		case 0:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'\t'}, Consumed: csiLen}
		case modShift:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyEscape, '[', 'Z'}, Consumed: csiLen}
		default:
			return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
		}
	}

	// Backspace (127 or 8).
	if cp == keyBackspace || cp == '\b' {
		switch mods {
		case 0, modShift:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyBackspace}, Consumed: csiLen}
		case modAlt:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyEscape, keyBackspace}, Consumed: csiLen}
		case modCtrl:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{23}, Consumed: csiLen} // Ctrl+W (delete word)
		default:
			return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
		}
	}

	// Space.
	if cp == ' ' {
		switch mods {
		case 0, modShift:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{' '}, Consumed: csiLen}
		case modAlt:
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyEscape, ' '}, Consumed: csiLen}
		default:
			return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
		}
	}

	// Kitty Private Use Area functional & keypad keys (U+E000..U+F8FF).
	if cp >= 57344 && cp <= 63743 {
		return decodeKittyPUAKey(cp, mods, csiLen)
	}

	// Ctrl+<key> (no Alt/Shift/Super/etc.).
	if mods == modCtrl {
		k := cp
		if (k < 0 || k > 127) && baseLayout > 0 && baseLayout <= 127 {
			k = baseLayout
		}
		switch {
		case k >= 'a' && k <= 'z':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{byte(k - 'a' + 1)}, Consumed: csiLen}
		case k >= 'A' && k <= 'Z':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{byte(k - 'A' + 1)}, Consumed: csiLen}
		case k == '[':
			return EnhancedKey{Kind: EnhancedEscape, Consumed: csiLen}
		case k == '@' || k == '2':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{0x00}, Consumed: csiLen}
		case k == '\\':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{0x1c}, Consumed: csiLen}
		case k == ']':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{0x1d}, Consumed: csiLen}
		case k == '^' || k == '6':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{0x1e}, Consumed: csiLen}
		case k == '_' || k == '/':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{0x1f}, Consumed: csiLen}
		case k == '?':
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{0x7f}, Consumed: csiLen}
		default:
			return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
		}
	}

	// Alt+<key> and Alt+Shift+<key>.
	if mods == modAlt || mods == (modAlt|modShift) {
		ch := resolveAltASCII(cp, shifted, baseLayout, mods == (modAlt|modShift))
		if ch != 0 {
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyEscape, ch}, Consumed: csiLen}
		}
		return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
	}

	// Unmodified or Shift-only printable text reported via CSI-u / CSI-27.
	if mods == 0 || mods == modShift {
		r := cp
		if mods == modShift {
			if shifted >= 32 && utf8.ValidRune(shifted) {
				r = shifted
			} else if r >= 'a' && r <= 'z' {
				r = r - 'a' + 'A'
			}
		}
		if r >= 32 && utf8.ValidRune(r) {
			var buf [utf8.UTFMax]byte
			n := utf8.EncodeRune(buf[:], r)
			return EnhancedKey{Kind: EnhancedBytes, Bytes: append([]byte(nil), buf[:n]...), Consumed: csiLen}
		}
	}

	return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
}

func resolveAltASCII(cp, shifted, baseLayout rune, withShift bool) byte {
	if withShift {
		if shifted >= 32 && shifted <= 126 {
			return byte(shifted)
		}
		if cp >= 'a' && cp <= 'z' {
			return byte(cp - 'a' + 'A')
		}
		if cp >= 32 && cp <= 126 {
			return byte(cp)
		}
		if baseLayout >= 'a' && baseLayout <= 'z' {
			return byte(baseLayout - 'a' + 'A')
		}
		if baseLayout >= 32 && baseLayout <= 126 {
			return byte(baseLayout)
		}
		return 0
	}
	if cp >= 32 && cp <= 126 {
		return byte(cp)
	}
	if baseLayout >= 32 && baseLayout <= 126 {
		return byte(baseLayout)
	}
	return 0
}

func decodeKittyPUAKey(cp rune, mods, csiLen int) EnhancedKey {
	// Keypad digits & operators when unmodified or shifted.
	if mods == 0 || mods == modShift {
		switch {
		case cp >= 57399 && cp <= 57408: // KP_0 .. KP_9
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{byte('0' + (cp - 57399))}, Consumed: csiLen}
		case cp == 57409: // KP_DECIMAL
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'.'}, Consumed: csiLen}
		case cp == 57410: // KP_DIVIDE
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'/'}, Consumed: csiLen}
		case cp == 57411: // KP_MULTIPLY
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'*'}, Consumed: csiLen}
		case cp == 57412: // KP_SUBTRACT
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'-'}, Consumed: csiLen}
		case cp == 57413: // KP_ADD
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'+'}, Consumed: csiLen}
		case cp == 57415: // KP_EQUAL
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{'='}, Consumed: csiLen}
		}
	}
	// Keypad navigation keys.
	var cursorFinal byte
	switch cp {
	case 57417: // KP_LEFT
		cursorFinal = 'D'
	case 57418: // KP_RIGHT
		cursorFinal = 'C'
	case 57419: // KP_UP
		cursorFinal = 'A'
	case 57420: // KP_DOWN
		cursorFinal = 'B'
	case 57423: // KP_HOME
		cursorFinal = 'H'
	case 57424: // KP_END
		cursorFinal = 'F'
	}
	if cursorFinal != 0 {
		if mods == 0 {
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyEscape, '[', cursorFinal}, Consumed: csiLen}
		}
		return EnhancedKey{Kind: EnhancedBytes, Bytes: formatCSIModFinal('1', mods+1, cursorFinal), Consumed: csiLen}
	}
	var tildeNum byte
	switch cp {
	case 57421: // KP_PAGE_UP
		tildeNum = '5'
	case 57422: // KP_PAGE_DOWN
		tildeNum = '6'
	case 57426: // KP_DELETE
		tildeNum = '3'
	}
	if tildeNum != 0 {
		if mods == 0 {
			return EnhancedKey{Kind: EnhancedBytes, Bytes: []byte{keyEscape, '[', tildeNum, '~'}, Consumed: csiLen}
		}
		return EnhancedKey{Kind: EnhancedBytes, Bytes: formatCSIModFinal(tildeNum, mods+1, '~'), Consumed: csiLen}
	}
	return EnhancedKey{Kind: EnhancedIgnore, Consumed: csiLen}
}

func formatCSIModFinal(prefix byte, mod int, final byte) []byte {
	out := make([]byte, 0, 10)
	out = append(out, keyEscape, '[', prefix, ';')
	out = strconv.AppendInt(out, int64(mod), 10)
	out = append(out, final)
	return out
}

func splitSemi(b []byte) (head, tail []byte, found bool) {
	for i := 0; i < len(b); i++ {
		if b[i] == ';' {
			return b[:i], b[i+1:], true
		}
	}
	return b, nil, false
}

func splitColon(b []byte) (head, tail []byte, found bool) {
	for i := 0; i < len(b); i++ {
		if b[i] == ':' {
			return b[:i], b[i+1:], true
		}
	}
	return b, nil, false
}

func parseUint(b []byte) (int, bool) {
	if len(b) == 0 || len(b) > 8 {
		return 0, false
	}
	val := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		val = val*10 + int(c-'0')
	}
	return val, true
}

func parseKeySubparams(b []byte) (cp, shifted, baseLayout rune, ok bool) {
	part1, rest, hasColon := splitColon(b)
	v1, ok := parseUint(part1)
	if !ok {
		return 0, 0, 0, false
	}
	cp = rune(v1)
	if !hasColon {
		return cp, 0, 0, true
	}
	part2, rest2, hasColon2 := splitColon(rest)
	if len(part2) > 0 {
		v2, ok := parseUint(part2)
		if !ok {
			return 0, 0, 0, false
		}
		shifted = rune(v2)
	}
	if !hasColon2 {
		return cp, shifted, 0, true
	}
	if _, _, extra := splitColon(rest2); extra {
		return 0, 0, 0, false
	}
	if len(rest2) > 0 {
		v3, ok := parseUint(rest2)
		if !ok {
			return 0, 0, 0, false
		}
		baseLayout = rune(v3)
	}
	return cp, shifted, baseLayout, true
}

func parseModAndEvent(b []byte) (modVal, eventType int, ok bool) {
	modPart, eventPart, hasColon := splitColon(b)
	if len(modPart) == 0 {
		modVal = 1
	} else {
		modVal, ok = parseUint(modPart)
		if !ok || modVal < 1 {
			return 0, 0, false
		}
	}
	if hasColon {
		if _, _, extra := splitColon(eventPart); extra {
			return 0, 0, false
		}
		if len(eventPart) > 0 {
			eventType, ok = parseUint(eventPart)
			if !ok {
				return 0, 0, false
			}
		}
	}
	return modVal, eventType, true
}
