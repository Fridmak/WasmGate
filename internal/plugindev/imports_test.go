package plugindev

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestGuestsHaveNoImports enforces I7.1/A44: a guest is a self-contained
// module, so the SDK must not add an import. The test parses the Wasm binary by
// hand (section id, ULEB128 size, import descriptors) and fails on any import,
// even one the SDK believes exists for a harmless runtime.
func TestGuestsHaveNoImports(t *testing.T) {
	t.Parallel()
	eventExports := []string{
		"wg_abi", "wg_caps", "wg_buf_ptr", "wg_buf_len", "wg_out_ptr", "wg_out_len", "on_event",
	}
	cases := []struct {
		name      string
		path      string
		required  bool
		exports   []string
		forbidden []string
	}{
		{
			name:     "secret_redact",
			path:     filepath.Join("..", "..", "plugins", "rust", "examples", "secret_redact", "secret_redact.wasm"),
			required: true,
			exports:  eventExports,
		},
		{
			name:     "template",
			path:     filepath.Join("..", "..", "plugins", "rust", "template", "testdata", "template.wasm"),
			required: false,
			exports:  eventExports,
		},
		{
			// The Go build is a lifecycle guest. It proves the TinyGo SDK adds
			// no import and that a lifecycle-only module does not accidentally
			// export the event surface, which the engine rejects.
			name:      "go_ipguard",
			path:      filepath.Join("..", "..", "plugins", "go", "examples", "ipguard", "ipguard.wasm"),
			required:  true,
			exports:   []string{"wg_abi", "wg_caps", "on_accept", "on_close"},
			forbidden: []string{"on_event", "wg_buf_ptr", "wg_out_ptr"},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(tc.path)
			if errors.Is(err, os.ErrNotExist) && !tc.required {
				t.Skipf("optional module %s is not built", tc.path)
			}
			if err != nil {
				t.Fatalf("read %s: %v", tc.path, err)
			}
			imports, exports, err := inspectWasm(raw)
			if err != nil {
				t.Fatalf("parse %s: %v", tc.path, err)
			}
			if len(imports) != 0 {
				t.Fatalf("%s declares %d import(s), want none (I7.1/A44): %v", tc.path, len(imports), imports)
			}
			for _, name := range tc.exports {
				if !exports[name] {
					t.Errorf("%s does not export %q", tc.path, name)
				}
			}
			for _, name := range tc.forbidden {
				if exports[name] {
					t.Errorf("%s exports %q, which its plan rejects", tc.path, name)
				}
			}
		})
	}
}

// inspectWasm returns the import names and the exported names of a WebAssembly
// 1.0 module. It reads only sections 2 and 7; all other sections are skipped.
func inspectWasm(raw []byte) (imports []string, exports map[string]bool, err error) {
	if len(raw) < 8 {
		return nil, nil, errors.New("module is shorter than the 8-byte header")
	}
	if string(raw[:4]) != "\x00asm" {
		return nil, nil, errors.New("bad Wasm magic")
	}
	if binary.LittleEndian.Uint32(raw[4:8]) != 1 {
		return nil, nil, fmt.Errorf("unsupported Wasm version %d", binary.LittleEndian.Uint32(raw[4:8]))
	}
	exports = make(map[string]bool)
	pos := 8
	for pos < len(raw) {
		id := raw[pos]
		pos++
		size, next, err := readULEBAt(raw, pos)
		if err != nil {
			return nil, nil, fmt.Errorf("section %d size: %w", id, err)
		}
		pos = next
		if size > uint64(len(raw)-pos) {
			return nil, nil, fmt.Errorf("section %d payload is truncated", id)
		}
		payload := raw[pos : pos+int(size)]
		switch id {
		case 2:
			imports, err = parseImports(payload)
		case 7:
			exports, err = parseExports(payload)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("section %d: %w", id, err)
		}
		pos += int(size)
	}
	return imports, exports, nil
}

// parseImports decodes the import section: a count followed by
// module name, field name, kind byte and the kind-specific descriptor.
func parseImports(payload []byte) ([]string, error) {
	count, pos, err := readULEBAt(payload, 0)
	if err != nil {
		return nil, err
	}
	imports := make([]string, 0, count)
	for i := uint64(0); i < count; i++ {
		module, next, err := readNameAt(payload, pos)
		if err != nil {
			return nil, fmt.Errorf("import %d module: %w", i, err)
		}
		pos = next
		field, next, err := readNameAt(payload, pos)
		if err != nil {
			return nil, fmt.Errorf("import %d field: %w", i, err)
		}
		pos = next
		if pos >= len(payload) {
			return nil, fmt.Errorf("import %d kind is truncated", i)
		}
		kind := payload[pos]
		pos++
		switch kind {
		case 0x00: // function: type index
			_, pos, err = readULEBAt(payload, pos)
		case 0x01: // table: reference type and limits
			if pos >= len(payload) {
				return nil, fmt.Errorf("import %d table type is truncated", i)
			}
			pos++ // reference type
			pos, err = skipLimits(payload, pos)
		case 0x02: // memory: limits
			pos, err = skipLimits(payload, pos)
		case 0x03: // global: value type and mutability
			if len(payload)-pos < 2 {
				return nil, fmt.Errorf("import %d global type is truncated", i)
			}
			pos += 2
		case 0x04: // tag: attribute and type index
			if pos >= len(payload) {
				return nil, fmt.Errorf("import %d tag type is truncated", i)
			}
			pos++ // attribute
			_, pos, err = readULEBAt(payload, pos)
		default:
			return nil, fmt.Errorf("import %q.%q has unknown kind 0x%02x", module, field, kind)
		}
		if err != nil {
			return nil, fmt.Errorf("import %q.%q: %w", module, field, err)
		}
		imports = append(imports, module+"."+field)
	}
	if pos != len(payload) {
		return nil, fmt.Errorf("import section has %d trailing bytes", len(payload)-pos)
	}
	return imports, nil
}

// parseExports decodes the export section: a count followed by
// name, kind byte and index.
func parseExports(payload []byte) (map[string]bool, error) {
	count, pos, err := readULEBAt(payload, 0)
	if err != nil {
		return nil, err
	}
	exports := make(map[string]bool, count)
	for i := uint64(0); i < count; i++ {
		name, next, err := readNameAt(payload, pos)
		if err != nil {
			return nil, fmt.Errorf("export %d name: %w", i, err)
		}
		pos = next
		if pos >= len(payload) {
			return nil, fmt.Errorf("export %q kind is truncated", name)
		}
		kind := payload[pos]
		pos++
		if kind > 0x04 {
			return nil, fmt.Errorf("export %q has unknown kind 0x%02x", name, kind)
		}
		_, pos, err = readULEBAt(payload, pos)
		if err != nil {
			return nil, fmt.Errorf("export %q index: %w", name, err)
		}
		exports[name] = true
	}
	if pos != len(payload) {
		return nil, fmt.Errorf("export section has %d trailing bytes", len(payload)-pos)
	}
	return exports, nil
}

// skipLimits advances over a limits descriptor: flags, minimum, and an
// optional maximum when bit 0 is set. Memory64 changes the width, not the
// encoding, so ULEB128 is enough for both.
func skipLimits(payload []byte, pos int) (int, error) {
	flags, pos, err := readULEBAt(payload, pos)
	if err != nil {
		return pos, err
	}
	_, pos, err = readULEBAt(payload, pos)
	if err != nil {
		return pos, err
	}
	if flags&0x01 != 0 {
		_, pos, err = readULEBAt(payload, pos)
	}
	return pos, err
}

func readNameAt(payload []byte, pos int) (string, int, error) {
	length, pos, err := readULEBAt(payload, pos)
	if err != nil {
		return "", pos, err
	}
	if length > uint64(len(payload)-pos) {
		return "", pos, fmt.Errorf("name length %d exceeds %d available bytes", length, len(payload)-pos)
	}
	return string(payload[pos : pos+int(length)]), pos + int(length), nil
}

func readULEBAt(payload []byte, pos int) (uint64, int, error) {
	if pos < 0 || pos > len(payload) {
		return 0, pos, fmt.Errorf("offset %d is outside a %d-byte payload", pos, len(payload))
	}
	var value uint64
	for i := 0; i < 10 && pos+i < len(payload); i++ {
		b := payload[pos+i]
		value |= uint64(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return value, pos + i + 1, nil
		}
	}
	return 0, pos, errors.New("truncated or overlong ULEB128")
}
