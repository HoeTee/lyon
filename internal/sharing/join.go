package sharing

import (
	"context"
	"errors"
	"os"
	"time"
)

type Mode string

const (
	ModeHost   Mode = "host"
	ModeClient Mode = "client"
)

type Link struct {
	Mode       Mode
	Host       *Host
	Client     *AttachClient
	Descriptor Descriptor
}

func AcquireOrAttach(ctx context.Context, sessionID string, probeTimeout time.Duration, makeHost func() (*Host, error)) (*Link, error) {
	var link Link
	if probeTimeout <= 0 {
		probeTimeout = time.Second
	}
	err := WithSessionLock(sessionID, func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		d, err := LoadDescriptorLocked(dir, sessionID)
		switch {
		case err == nil:
			probe, cancel := context.WithTimeout(ctx, probeTimeout)
			_, alive := ProbeDescriptor(probe, d)
			cancel()
			if err := ctx.Err(); err != nil {
				return err
			}
			if alive && d.SessionID == sessionID {
				link = Link{Mode: ModeClient, Client: NewAttachClient(d), Descriptor: d}
				return nil
			}
			if err := RemoveDescriptorIfMatchLocked(dir, sessionID, d.Token); err != nil {
				return err
			}
		case !errors.Is(err, os.ErrNotExist):
			return err
		}
		h, err := makeHost()
		if err != nil {
			return err
		}
		link = Link{Mode: ModeHost, Host: h, Descriptor: h.Descriptor()}
		if h.SessionID() != sessionID {
			return errors.New("host session ID mismatch")
		}
		return SaveDescriptorLocked(dir, link.Descriptor)
	})
	if err != nil {
		// Close acquires the session lock, so clean up only after releasing it.
		if link.Host != nil {
			link.Host.Close()
		}
		return nil, err
	}
	return &link, nil
}
