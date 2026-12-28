package handsv1

import (
	"errors"
	"google.golang.org/protobuf/encoding/protowire"
)

// Only the new DesktopStream uses binary protobuf framing. Connect and relay
// keep their existing JSON codec; video never incurs base64 expansion.
func (f *DesktopFrame) marshalWire() []byte {
	b := make([]byte, 0, len(f.Data)+128)
	for i, s := range [...]string{f.StreamID, f.WorkspaceID, f.BotID, f.Kind} {
		b = protowire.AppendString(protowire.AppendTag(b, protowire.Number(i+1), protowire.BytesType), s)
	}
	if len(f.Data) > 0 {
		b = protowire.AppendBytes(protowire.AppendTag(b, 5, protowire.BytesType), f.Data)
	}
	if f.Error != "" {
		b = protowire.AppendString(protowire.AppendTag(b, 6, protowire.BytesType), f.Error)
	}
	return b
}
func (f *DesktopFrame) unmarshalWire(b []byte) error {
	*f = DesktopFrame{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		if num > 6 {
			n = protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				return protowire.ParseError(n)
			}
			b = b[n:]
			continue
		}
		if typ != protowire.BytesType {
			return errors.New("invalid desktop wire type")
		}
		data, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			f.StreamID = string(data)
		case 2:
			f.WorkspaceID = string(data)
		case 3:
			f.BotID = string(data)
		case 4:
			f.Kind = string(data)
		case 5:
			f.Data = append([]byte(nil), data...)
		case 6:
			f.Error = string(data)
		}
	}
	return nil
}
