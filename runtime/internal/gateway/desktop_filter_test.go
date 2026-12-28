package gateway

import (
	"bytes"
	"testing"
)

func TestDesktopRFBStreamFence(t *testing.T) {
	hello := []byte("RFB 003.008\n\x01\x01")
	format := make([]byte, 20)
	enc := []byte{2, 0, 0, 1, 0, 0, 0, 4}
	update := []byte{3, 1, 0, 0, 0, 0, 0, 5, 0, 5}
	key := []byte{4, 1, 0, 0, 0, 0, 0, 65}
	pointer := []byte{5, 1, 0, 0, 0, 0}
	clip := []byte{6, 0, 0, 0, 0, 0, 0, 3, 4, 5, 6}
	all := bytes.Join([][]byte{hello, format, key, enc, pointer, clip, update}, nil)
	for split := 1; split <= len(all); split++ {
		var f rfbFilter
		var out bytes.Buffer
		control := false
		feed := func(data []byte) {
			t.Helper()
			if err := f.feed(data, func() bool { return control }, func(b []byte) error { out.Write(b); return nil }); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < len(all); i += split {
			feed(all[i:min(i+split, len(all))])
		}
		control = true
		feed(key)
		feed(pointer)
		feed(clip)
		control = false
		feed(key)
		if !bytes.Equal(out.Bytes(), bytes.Join([][]byte{hello, format, enc, update, key, pointer, clip}, nil)) {
			t.Fatal(split, out.Bytes())
		}
	}
	for _, bad := range [][]byte{[]byte("RFB 003.003\n"), append(bytes.Clone(hello), 255), append(bytes.Clone(hello), 6, 0, 0, 0, 127, 255, 255, 255), []byte("RFB 003.008\n\x01\x00")} {
		var f rfbFilter
		if f.feed(bad, func() bool { return true }, func([]byte) error { return nil }) == nil {
			t.Fatal("accepted malformed RFB", bad)
		}
	}
}
