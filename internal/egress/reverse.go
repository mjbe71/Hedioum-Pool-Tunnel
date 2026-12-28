package egress

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/hedioum/Hedioum-Pool-Tunnel/config"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/mimic"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/netx"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/reverse"
)

const reverseStableAge = 10 * time.Second

type reversePipeEnd struct {
	session *yamux.Session
	failed  bool
}

type reverseScale struct {
	target    int
	lastUp    time.Time
	idleSince time.Time
}

func (s *reverseScale) update(now time.Time, minPipes, maxPipes, active, streams int) {
	if streams == 0 {
		if s.idleSince.IsZero() {
			s.idleSince = now
		}
		if s.target > minPipes && now.Sub(s.idleSince) >= 3*time.Minute {
			s.target--
			s.idleSince = now
		}
		return
	}
	s.idleSince = time.Time{}
	if active >= s.target && active < maxPipes && streams >= 6*active && now.Sub(s.lastUp) >= 10*time.Second {
		s.target = active + 1
		s.lastUp = now
	}
}

func runReverseHub(ctx context.Context, settings config.ReverseHub) {
	maxPipes := max(settings.Pipes, settings.MaxPipes)
	ended := make(chan reversePipeEnd, maxPipes)
	active := make(map[*yamux.Session]struct{}, maxPipes)
	scale := reverseScale{target: settings.Pipes}
	var rescale <-chan time.Time
	if maxPipes > settings.Pipes {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		rescale = ticker.C
	}
	scaleAt := func(now time.Time) {
		streams := 0
		for session := range active {
			streams += max(0, session.NumStreams()-1) // exclude the retirement-control stream
		}
		// Reducing the target only suppresses replacement. A live pipe drains on
		// the hub's schedule, so a new stream cannot race with an idle close.
		scale.update(now, settings.Pipes, maxPipes, len(active), streams)
	}
	backoff := time.Duration(0)
	var retryAt time.Time
	failedDial := func() {
		backoff = reverseBackoff(backoff)
		retryAt = time.Now().Add(backoff)
	}
	update := func(end reversePipeEnd) {
		delete(active, end.session)
		if end.failed {
			failedDial()
		} else {
			backoff = 0
			retryAt = time.Time{}
		}
	}
	for ctx.Err() == nil {
		if len(active) >= scale.target {
			select {
			case end := <-ended:
				update(end)
			case now := <-rescale:
				scaleAt(now)
			case <-ctx.Done():
				return
			}
			continue
		}
		select {
		case end := <-ended:
			update(end)
			continue
		default:
		}
		if delay := time.Until(retryAt); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case end := <-ended:
				timer.Stop()
				update(end)
				continue
			case <-timer.C:
			}
		}
		session, control, err := dialReverseHub(ctx, settings)
		if err != nil {
			failedDial()
			if ctx.Err() == nil {
				slog.Warn("reverse pipe unavailable", "hub", settings.Address, "retry_in", backoff, "err", err)
			}
			continue
		}
		active[session] = struct{}{}
		started := time.Now()
		go func() {
			stop := context.AfterFunc(ctx, func() { session.Close() })
			defer stop()
			handleYamuxSession(session, nil)
		}()
		go func() {
			retiring := readReverseSignal(control, reverse.Retiring) == nil
			control.Close()
			if !retiring {
				session.Close()
			}
			select {
			case ended <- reversePipeEnd{session, !retiring && time.Since(started) < reverseStableAge}:
			case <-ctx.Done():
			}
		}()
	}
}

func reverseBackoff(previous time.Duration) time.Duration {
	return min(time.Minute, max(2*time.Second, 2*previous))
}

func dialReverseHub(ctx context.Context, settings config.ReverseHub) (*yamux.Session, *yamux.Stream, error) {
	dialer := net.Dialer{Timeout: reverse.ControlTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", settings.Address)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	netx.SetKeepAlive(conn)
	host, _, _ := net.SplitHostPort(settings.Address)
	mimicClient := &mimic.TLSClient{Token: settings.Token, ServerName: host}
	secure, err := mimicClient.Dial(conn)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	session, err := yamux.Server(netx.CoalesceYamux(netx.IdleTimeout(secure, pipeIdleTimeout)), foreignYamuxConfig())
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	timer := time.AfterFunc(reverse.ControlTimeout, func() { session.Close() })
	control, err := session.AcceptStream()
	if err == nil {
		err = readReverseSignal(control, reverse.Admitted)
	}
	if !timer.Stop() || err != nil {
		session.Close()
		return nil, nil, fmt.Errorf("hub did not admit reverse pipe")
	}
	return session, control, nil
}

func readReverseSignal(control io.Reader, expected byte) error {
	var data [1]byte
	if _, err := io.ReadFull(control, data[:]); err != nil {
		return err
	}
	if data[0] != expected {
		return fmt.Errorf("unexpected reverse pipe control message")
	}
	return nil
}
