package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/relay"
)

// exchange couples one request with its response. The request goroutine waits
// on respDone before it reads the next head (I2b.1); the response goroutine
// waits on reqDone only to drain an early final response (I2b.6).
type exchange struct {
	headReq  bool
	reqLeft  atomic.Int64 // declared body bytes not yet handed to a unit; -1 = open chunked body
	reqDone  chan struct{}
	respDone chan struct{}
	// early is set by the response goroutine when the final response arrived
	// while the request body was still being read. The request goroutine then
	// must not read the next head.
	early atomic.Bool
}

// reqOpen marks a chunked request body whose length is not declared. The
// response direction treats it as unfinished until the chunked relay ends.
const reqOpen = int64(-1)

// run holds the per-invocation state of one Session. Session itself carries
// the policy and the prepared first request, so Run does not mutate it except
// for the state slots reset at close.
type run struct {
	s      *Session
	client net.Conn
	server net.Conn
	pre    Preread
	cancel context.CancelFunc
	close  func()
	rx     int64
	tx     int64
	idle   atomic.Bool
	touch  func()
}

// Run drives both directions of one prepared session. It returns after both
// goroutines finish and both sockets are closed.
//
// pre must carry exactly the first head inspected by PrepareRequest, followed
// by any bytes read past it. The request goroutine starts from those bytes; the
// response goroutine reads the upstream directly.
func (s *Session) Run(ctx context.Context, pre Preread, client, server net.Conn) (Result, error) {
	if !s.ready {
		return Result{}, errors.New("proxy: session request was not prepared")
	}
	if pre.headLen != s.first.headLen {
		return Result{}, errors.New("proxy: preread head does not match the prepared request")
	}
	if s.firstMode() && len(pre.prefix)-pre.headLen != s.first.bodyLen {
		return Result{}, errors.New("proxy: preread body does not match the prepared request")
	}
	ctx, cancel := context.WithCancel(ctx)
	r := &run{s: s, client: client, server: server, pre: pre, cancel: cancel}
	r.close = sync.OnceFunc(func() {
		cancel()
		_ = server.Close()
		_ = client.Close()
	})
	stopCancel := context.AfterFunc(ctx, r.close)
	defer stopCancel()
	touch, stopIdle := watchIdle(s.o.IdleTimeout, func() {
		r.idle.Store(true)
		r.close()
	})
	defer stopIdle()
	r.touch = touch

	exCh := make(chan *exchange)
	var wg sync.WaitGroup
	var reqErr, respErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(exCh)
		reqErr = r.guard(func() error { return r.request(ctx, exCh) })
	}()
	go func() {
		defer wg.Done()
		respErr = r.guard(func() error { return r.response(ctx, exCh) })
	}()
	wg.Wait()
	r.close()
	s.states.reset()
	s.resetOverlap()
	return Result{Rx: r.rx, Tx: r.tx, Close: r.reason(reqErr, respErr)}, firstError(reqErr, respErr)
}

// guard contains a panic to the connection and converts every error into a
// close of both sides (I2b.3). It mirrors the containment of the opaque relay.
func (r *run) guard(fn func() error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.Default().Error("proxy HTTP session panicked", "panic", rec, "stack", string(debug.Stack()))
			err = errors.New("proxy: session panicked")
			r.close()
		}
	}()
	err = fn()
	if err != nil {
		r.close()
	}
	return err
}

// request reads and forwards requests until the client closes cleanly between
// messages, a verdict or framing error ends the connection, or a head-first
// session completes its single exchange.
func (r *run) request(ctx context.Context, exCh chan<- *exchange) error {
	s := r.s
	buf := relay.GetBuffer()
	defer relay.PutBuffer(buf)
	if s.firstMode() {
		return r.requestFirst(ctx, exCh, *buf)
	}
	rd := newConnReader(r.client, r.pre.prefix[r.pre.headLen:], r.touch)

	head := s.first.head
	headReq := s.first.headReq
	framing := s.first.framing
	first := true
	for {
		if !first {
			h, err := rd.readHead(s.o.MaxHeader, s.o.InspectTimeout)
			if err != nil {
				if err == io.EOF {
					return nil
				}
				s.metrics.HeaderIncomplete()
				return fmt.Errorf("%w: request head: %v", framer.ErrFraming, err)
			}
			nextHeadReq, nextHead, f, verdict, err := s.prepareHead(ctx, h, false)
			if err != nil {
				s.metrics.RejectPlugin()
				return err
			}
			if verdict != abi4.VerdictAllow {
				s.metrics.RejectPlugin()
				return errDenied
			}
			head, headReq, framing = nextHead, nextHeadReq, f
		}
		first = false
		// A framed request head is written before the exchange is announced,
		// so a failing response direction cannot close the connection before
		// the backend sees the request. A buffered head is withheld with the
		// body and written by relayBody after the body verdict (I2d.1).
		buffered := s.o.BodyMode == BodyBuffered && s.eng.Plan().Has(abi4.PhaseRequestBody)
		if !buffered {
			if err := writeAll(r.server, head, &r.tx, r.touch); err != nil {
				return err
			}
		}
		ex := &exchange{headReq: headReq, reqDone: make(chan struct{}), respDone: make(chan struct{})}
		if framing.Kind == framer.Chunked {
			ex.reqLeft.Store(reqOpen)
		} else {
			ex.reqLeft.Store(framing.Length)
		}
		select {
		case exCh <- ex:
		case <-ctx.Done():
			return ctx.Err()
		}
		err := func() error {
			// Close reqDone even if relayBody panics: the response goroutine
			// waits on it to drain an early final response.
			defer close(ex.reqDone)
			return s.relayBody(ctx, dirRequest, ex, head, !buffered, rd, framing, r.server, *buf, &r.tx, r.touch)
		}()
		if err != nil {
			s.metrics.RejectPlugin()
			return err
		}
		if ex.early.Load() {
			// The response goroutine aborted the upload. It closes both sides
			// after reqDone; reading the next head would race that close.
			return nil
		}
		select {
		case <-ex.respDone:
		case <-ctx.Done():
			return ctx.Err()
		}
		if s.o.HeadPolicy == HeadFirst {
			return nil
		}
	}
}

// requestFirst drives the single exchange of a first-only session with a body
// policy. The head and the request body bytes already read before the dial are
// written before the exchange is announced, exactly as the headers path
// replayed its preread; the rest of the body follows one inspected read at a
// time.
func (r *run) requestFirst(ctx context.Context, exCh chan<- *exchange, buf []byte) error {
	s := r.s
	preBody := r.pre.prefix[r.pre.headLen:]
	if err := writeAll(r.server, s.first.head, &r.tx, r.touch); err != nil {
		return err
	}
	if len(preBody) > 0 {
		if err := writeAll(r.server, preBody, &r.tx, r.touch); err != nil {
			return err
		}
	}
	left := s.first.framing.Length - int64(len(preBody))
	ex := &exchange{headReq: s.first.headReq, reqDone: make(chan struct{}), respDone: make(chan struct{})}
	ex.reqLeft.Store(left)
	select {
	case exCh <- ex:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := func() error {
		// Close reqDone even if the relay panics: the response goroutine waits
		// on it to drain an early final response.
		defer close(ex.reqDone)
		return s.relayFirstBody(ctx, dirRequest, ex, r.client, left, len(preBody) > 0, r.server, buf, &r.tx, r.touch)
	}()
	if err != nil {
		s.metrics.RejectPlugin()
		return err
	}
	if ex.early.Load() {
		return nil
	}
	select {
	case <-ex.respDone:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// response reads and forwards one response per request. It starts as soon as
// the request head is on the wire, so an early final response can terminate an
// unfinished upload.
func (r *run) response(ctx context.Context, exCh <-chan *exchange) error {
	rd := newConnReader(r.server, nil, r.touch)
	if r.s.firstMode() {
		// The one-exchange path holds a coalesced body with the head until the
		// body verdict is known, so it reads with the relay buffer size.
		rd.wide = true
		rd.chunk = relay.IdleBufferSize
	}
	buf := relay.GetBuffer()
	defer relay.PutBuffer(buf)
	for {
		var ex *exchange
		select {
		case next, ok := <-exCh:
			if !ok {
				return nil
			}
			ex = next
		case <-ctx.Done():
			return ctx.Err()
		}
		var (
			early bool
			err   error
		)
		if r.s.firstMode() {
			early, err = r.responseExchangeFirst(ctx, ex, rd, *buf)
		} else {
			early, err = r.responseExchange(ctx, ex, rd, *buf)
		}
		if err != nil {
			// The response direction is ending. Bytes already received from
			// the client still go to the backend before both sides close.
			r.abortUpload(ex)
			return err
		}
		if early {
			r.abortUpload(ex)
			r.close()
			return nil
		}
		if r.s.o.HeadPolicy == HeadFirst {
			return nil
		}
	}
}

// responseExchange reads and forwards one response. early reports that the
// final response completed while the request body was still outstanding; the
// caller then aborts the remaining upload.
func (r *run) responseExchange(ctx context.Context, ex *exchange, rd *connReader, buf []byte) (early bool, err error) {
	s := r.s
	head, err := rd.readHead(s.o.MaxHeader, s.o.InspectTimeout)
	if err != nil {
		s.metrics.HeaderIncomplete()
		return false, fmt.Errorf("%w: response head: %v", framer.ErrFraming, err)
	}
	outHead, f, err := s.prepareResponse(ctx, head, ex.headReq)
	if err != nil {
		s.metrics.RejectPlugin()
		return false, err
	}
	if err := s.relayBody(ctx, dirResponse, nil, outHead, false, rd, f, r.client, buf, &r.rx, r.touch); err != nil {
		s.metrics.RejectPlugin()
		return false, err
	}
	if ex.reqLeft.Load() != 0 {
		return true, nil
	}
	close(ex.respDone)
	return false, nil
}

// responseExchangeFirst reads one response head together with the body bytes
// coalesced with it, applies the head and body verdicts, and only then writes
// the inspected block to the client. A refused or crossing read leaves zero
// response bytes at the client, matching the headers path.
func (r *run) responseExchangeFirst(ctx context.Context, ex *exchange, rd *connReader, buf []byte) (early bool, err error) {
	s := r.s
	head, err := rd.readHead(s.o.MaxHeader, s.o.InspectTimeout)
	if err != nil {
		s.metrics.HeaderIncomplete()
		return false, fmt.Errorf("%w: response head: %v", framer.ErrFraming, err)
	}
	// The head reader may have over-read body bytes. They belong to this
	// message and are inspected as one block before anything is written.
	tail := rd.pending
	rd.pending = nil
	outHead, f, err := s.prepareResponse(ctx, head, ex.headReq)
	if err != nil {
		s.metrics.RejectPlugin()
		return false, err
	}
	left, started, err := s.acceptFirstBody(ctx, dirResponse, tail, f.Length, false, nil)
	if err != nil {
		s.metrics.RejectPlugin()
		return false, err
	}
	if err := writeAll(r.client, outHead, &r.rx, r.touch); err != nil {
		return false, err
	}
	if len(tail) > 0 {
		if err := writeAll(r.client, tail, &r.rx, r.touch); err != nil {
			return false, err
		}
	}
	if left > 0 {
		if err := s.relayFirstBody(ctx, dirResponse, nil, r.server, left, started, r.client, buf, &r.rx, r.touch); err != nil {
			s.metrics.RejectPlugin()
			return false, err
		}
	}
	if ex.reqLeft.Load() != 0 {
		return true, nil
	}
	close(ex.respDone)
	return false, nil
}

// prepareResponse parses one response head and dispatches its head event when
// the plan asks for it. It returns the head to forward: the input head, or the
// head rebuilt by header ops. Framing is derived from the input head because
// header ops never touch the framing names.
func (s *Session) prepareResponse(ctx context.Context, head []byte, headReq bool) (outHead []byte, f framer.Framing, err error) {
	var index [abi4.DefaultHeaderIndexCap]abi4.Ent
	n, line, err := abi4.SplitResponseHeaders(head, index[:])
	if err != nil {
		return nil, framer.Framing{}, err
	}
	status, _ := strconv.Atoi(string(head[line.PathOff : line.PathOff+uint32(line.PathLen)]))
	f, err = framer.ResponseFraming(head, index[:n], status, headReq, s.limits())
	if err != nil {
		return nil, framer.Framing{}, err
	}
	if !s.eng.Plan().Has(abi4.PhaseResponseHeaders) {
		return head, f, nil
	}
	verdict, out, err := s.inspectHead(ctx, dirResponse, abi4.PhaseResponseHeaders, head, index[:n], &line, abi4.PreDialMeta{}, false)
	if err != nil {
		return nil, framer.Framing{}, err
	}
	if verdict != abi4.VerdictAllow {
		return nil, framer.Framing{}, errDenied
	}
	return out, f, nil
}

// relayBody forwards one message head and body. A unit is written only after
// its event was allowed (I2b.2); nothing is written from a truncated read. The
// adapter is the only place that knows the framing (I2b.10). headSent reports
// that the caller already wrote head in its original position.
//
// In buffered mode the head is withheld together with the body until the single
// body event returned its verdict (I2d.1). A deny, a framing error or an
// oversize body therefore leaves zero bytes of the message at the peer.
func (s *Session) relayBody(ctx context.Context, dir direction, ex *exchange, head []byte, headSent bool, rd *connReader, framing framer.Framing, dst io.Writer, buf []byte, total *int64, touch func()) error {
	phase := phaseFor(dir)
	if framing.Kind == framer.SSE {
		phase = abi4.PhaseSSEEvent
	}
	inspect := s.eng.Plan().Has(phase)
	buffered := inspect && s.o.BodyMode == BodyBuffered
	adapter, err := s.bodyAdapter(inspect, head, rd, framing)
	if err != nil {
		return err
	}
	if closer, ok := adapter.(interface{ Close() }); ok {
		defer closer.Close()
	}
	if ex != nil && framing.Kind == framer.Chunked {
		// A chunked request body has no declared length. The exchange is open
		// until the chunked relay ends, so an early final response still
		// aborts the upload.
		defer ex.reqLeft.Store(0)
	}
	var headOut wholeMessageAdapter
	if buffered {
		var ok bool
		headOut, ok = adapter.(wholeMessageAdapter)
		if !ok {
			return errors.New("proxy: buffered body adapter cannot rewrite the head")
		}
	}
	headWritten := headSent
	if !buffered && !headWritten {
		if err := writeAll(dst, head, total, touch); err != nil {
			return err
		}
		headWritten = true
	}
	unitBuf := buf
	if inspect && s.o.Mutation == MutationReplace && len(unitBuf) > mutationUnit {
		// A replacement plus the returned state must fit the default OUT
		// window, so a mutating event uses the same 2 KiB chunk as the
		// existing framed path.
		unitBuf = unitBuf[:mutationUnit]
	}
	for {
		unit, err := adapter.Next(unitBuf)
		if err == io.EOF {
			if !headWritten {
				return writeAll(dst, headOut.Head(), total, touch)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if ex != nil && !buffered && framing.Kind != framer.Chunked {
			// Charge only fresh bytes: a holdback unit starts with the tail of
			// the previous unit, which was already charged when it was read.
			ex.reqLeft.Add(-int64(unit.Read))
		}
		if inspect {
			result, err := s.dispatchBodyUnit(ctx, phase, dir, unit.Payload, unit.Flags)
			if err != nil {
				return err
			}
			if unit.Flags&abi4.FlagTruncated == 0 {
				if buffered {
					if result.MutationPresent {
						return errBufferedMutation
					}
					if err := s.checkBodyReplace(result); err != nil {
						return err
					}
					if result.BodyReplacePresent {
						if err := adapter.Replace(Decision{BodyReplace: result.BodyReplace, BodyReplacePresent: true}); err != nil {
							return err
						}
					}
				} else {
					if err := s.checkBodyMutation(len(unit.Payload), result); err != nil {
						return err
					}
					if result.MutationPresent {
						if err := adapter.Replace(Decision{Mutation: result.Mutation, MutationPresent: true}); err != nil {
							return err
						}
					}
				}
				if err := s.applyBodySpans(unit.Wire, adapter.FreshMapping(), result); err != nil {
					return err
				}
				if err := s.commitBodyState(dir, result); err != nil {
					return err
				}
			}
		}
		if unit.Flags&abi4.FlagTruncated != 0 {
			continue
		}
		n := adapter.Confirmed()
		wire := unit.Wire
		if headOut != nil {
			wire = headOut.Body()
		}
		if n > len(wire) {
			return errors.New("proxy: body adapter confirmed more bytes than it produced")
		}
		if !headWritten {
			if err := writeAll(dst, headOut.Head(), total, touch); err != nil {
				return err
			}
			headWritten = true
		}
		if ex != nil && buffered {
			// The adapter consumed the whole declared body before the head was
			// written, so no client read remains for an early response to abort.
			ex.reqLeft.Store(0)
		}
		if n <= 0 {
			continue
		}
		if err := writeAll(dst, wire[:n], total, touch); err != nil {
			return err
		}
	}
}

// earlyDrainGrace bounds how long a final response waits for a request body
// that was already read from the client to reach the backend. The normal case
// finishes in one write; the bound covers a backend that has stopped reading.
const earlyDrainGrace = time.Second

// abortUpload stops the part of the request body that still needs a client
// read while letting the request goroutine forward bytes it already holds. It
// moves the client read deadline into the past, marks the exchange so the
// request goroutine does not read the next head, and waits (bounded) for the
// body relay to finish. It is a no-op when the body is already complete.
func (r *run) abortUpload(ex *exchange) {
	if ex == nil || ex.reqLeft.Load() == 0 {
		return
	}
	ex.early.Store(true)
	_ = r.client.SetReadDeadline(time.Now())
	timer := time.NewTimer(earlyDrainGrace)
	defer timer.Stop()
	select {
	case <-ex.reqDone:
	case <-timer.C:
	}
}

// mutationUnit is the largest body unit when a guest may replace payload
// bytes. It keeps a replacement plus the state section inside the OUT window.
const mutationUnit = 2048

// phaseFor maps a direction to its body event phase.
func phaseFor(dir direction) abi4.Phase {
	if dir == dirRequest {
		return abi4.PhaseRequestBody
	}
	return abi4.PhaseResponseBody
}

// writeAll writes data completely and accounts the bytes in one goroutine.
func writeAll(dst io.Writer, data []byte, total *int64, touch func()) error {
	for len(data) > 0 {
		n, err := dst.Write(data)
		*total += int64(n)
		if n > 0 {
			touch()
		}
		data = data[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// reason classifies the session end for Result. The classification is
// informational: the handler only uses the byte counts.
func (r *run) reason(reqErr, respErr error) CloseReason {
	if r.idle.Load() {
		return CloseIdle
	}
	err := firstError(reqErr, respErr)
	switch {
	case err == nil, errors.Is(err, io.EOF):
		return CloseEOF
	case errors.Is(err, errDenied):
		return CloseDenied
	case errors.Is(err, framer.ErrFraming), errors.Is(err, framer.ErrTooLarge),
		errors.Is(err, errHeadTooLarge), errors.Is(err, errHTTP2Preface):
		return CloseFraming
	default:
		return CloseReset
	}
}

// firstError prefers a real failure over the context cancellation that the
// peer's close produces, so the reported cause names the trigger.
func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, net.ErrClosed) {
			return err
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// watchIdle closes a connection that is silent in both directions for idle.
// touch is called after every successful read and write; the timer reset is
// guarded by a mutex so the two directions can share it. A zero idle disables
// the watchdog.
func watchIdle(idle time.Duration, expire func()) (touch, stop func()) {
	if idle <= 0 {
		return func() {}, func() {}
	}
	var mu sync.Mutex
	stopped := false
	deadline := time.Now().Add(idle)
	var timer *time.Timer
	mu.Lock()
	timer = time.AfterFunc(idle, func() {
		mu.Lock()
		if stopped {
			mu.Unlock()
			return
		}
		if left := time.Until(deadline); left > 0 {
			timer.Reset(left)
			mu.Unlock()
			return
		}
		mu.Unlock()
		expire()
	})
	mu.Unlock()
	touch = func() {
		mu.Lock()
		deadline = time.Now().Add(idle)
		mu.Unlock()
	}
	stop = func() {
		mu.Lock()
		stopped = true
		timer.Stop()
		mu.Unlock()
	}
	return touch, stop
}
