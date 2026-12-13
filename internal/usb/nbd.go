//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// nbdEnd is how a served connection ended.
type nbdEnd int

const (
	// nbdDisconnected: the client said goodbye (NBD_CMD_DISC): QEMU let go of the disk.
	nbdDisconnected nbdEnd = iota
	// nbdClosed: the client went away without a goodbye (QEMU ended).
	nbdClosed
	// nbdAborted: the client gave up during the negotiation, or named an export
	// this server does not have.
	nbdAborted
	// nbdProtocolError: the client sent something that is not NBD.
	nbdProtocolError
	// nbdDiskGone: the disk behind the store went away.
	nbdDiskGone
	// nbdCancelled: the server was told to stop.
	nbdCancelled
)

func (e nbdEnd) String() string {
	switch e {
	case nbdDisconnected:
		return "disconnected"
	case nbdClosed:
		return "closed"
	case nbdAborted:
		return "aborted"
	case nbdProtocolError:
		return "protocol error"
	case nbdDiskGone:
		return "disk gone"
	}
	return "cancelled"
}

// The NBD protocol's constants. Reference:
// https://github.com/NetworkBlockDevice/nbd/blob/master/doc/proto.md
const (
	nbdMagic             uint64 = 0x4e42444d41474943
	nbdIHaveOpt          uint64 = 0x49484156454f5054
	nbdOptReplyMagic     uint64 = 0x0003e889045565a9
	nbdRequestMagic      uint32 = 0x25609513
	nbdSimpleReply       uint32 = 0x67446698
	nbdFlagFixedNewstyle uint16 = 1
	nbdFlagNoZeroes      uint16 = 2

	nbdOptExportName uint32 = 1
	nbdOptAbort      uint32 = 2
	nbdOptList       uint32 = 3
	nbdOptInfo       uint32 = 6
	nbdOptGo         uint32 = 7

	nbdRepAck        uint32 = 1
	nbdRepServer     uint32 = 2
	nbdRepInfo       uint32 = 3
	nbdRepErrUnsup   uint32 = 0x80000001
	nbdRepErrInvalid uint32 = 0x80000003
	nbdRepErrUnknown uint32 = 0x80000006
	nbdRepErrTooBig  uint32 = 0x80000009

	nbdInfoExport    uint16 = 0
	nbdInfoBlockSize uint16 = 3

	nbdTxHasFlags  uint16 = 1
	nbdTxReadOnly  uint16 = 2
	nbdTxSendFlush uint16 = 4
	nbdTxSendFua   uint16 = 8

	nbdCmdRead  uint16 = 0
	nbdCmdWrite uint16 = 1
	nbdCmdDisc  uint16 = 2
	nbdCmdFlush uint16 = 3
	nbdCmdFua   uint16 = 1

	nbdEPERM  uint32 = 1
	nbdEIO    uint32 = 5
	nbdEINVAL uint32 = 22
)

// nbdDefaultExport is the export name QEMU is told to open.
const nbdDefaultExport = "disk"

const (
	nbdMaxRequest  = 32 << 20
	nbdMaxInFlight = 16
	nbdBudgetMiB   = 64
)

// nbdServer is a Network Block Device server for one disk and one client, QEMU's
// nbd block driver. It speaks the fixed newstyle negotiation (NBD_OPT_GO,
// NBD_OPT_INFO, NBD_OPT_EXPORT_NAME, NBD_OPT_LIST, NBD_OPT_ABORT; every other
// option is answered "unsupported", so QEMU falls back to simple replies) and the
// commands READ, WRITE (with FUA), FLUSH and DISC. Requests run side by side, as
// many as QEMU sends (it keeps at most 16 in flight); replies go out one at a
// time in the order the requests finish. Requests that are not whole sectors, or
// lie outside the disk, are refused one by one without dropping the connection.
type nbdServer struct {
	store  blockStore
	log    func(string)
	export string

	// The counters are atomic: the requests of a connection run side by side, so
	// several of them add to these at once, and the closing log reads them after
	// the last one has finished.
	reads, writes, flushes, readBytes, writtenBytes, errors atomic.Int64
}

func newNBDServer(store blockStore, log func(string)) *nbdServer {
	if log == nil {
		log = func(string) {}
	}
	return &nbdServer{store: store, log: log, export: nbdDefaultExport}
}

// transmissionFlags is what QEMU is told: read-only or not, and that flush and
// FUA are understood.
func (s *nbdServer) transmissionFlags() uint16 {
	flags := nbdTxHasFlags | nbdTxSendFlush
	if s.store.ReadOnly() {
		flags |= nbdTxReadOnly
	} else {
		flags |= nbdTxSendFua
	}
	return flags
}

// serve accepts the first client that connects and serves it until it goes;
// every later connection is closed at once, so the disk has one writer. It
// returns how the first connection ended.
func (s *nbdServer) serve(listener net.Listener) (nbdEnd, error) {
	first, err := listener.Accept()
	if err != nil {
		return nbdCancelled, err
	}
	s.log("a client connected")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			other, err := listener.Accept()
			if err != nil {
				return
			}
			s.log("a second connection was refused")
			_ = other.Close()
		}
	}()
	end := s.serveConnection(first)
	_ = listener.Close()
	<-done
	return end, nil
}

// serveConnection negotiates and serves one connection until it ends; the
// connection is closed on return.
func (s *nbdServer) serveConnection(conn net.Conn) nbdEnd {
	defer conn.Close()
	var end nbdEnd
	refused, err := s.negotiate(conn)
	switch {
	case err != nil:
		s.log("negotiation: " + err.Error())
		end = nbdClosed
	case refused != nil:
		end = *refused
	default:
		end = s.transmit(conn)
	}
	s.log("connection ended (" + end.String() + "): " +
		itoa(int(s.reads.Load())) + " reads, " + itoa(int(s.writes.Load())) + " writes, " +
		itoa(int(s.flushes.Load())) + " flushes, " + itoa(int(s.errors.Load())) + " errors, " +
		itoa(int(s.readBytes.Load()>>20)) + " MiB read, " +
		itoa(int(s.writtenBytes.Load()>>20)) + " MiB written")
	return end
}

// ---- negotiation ----

func (s *nbdServer) names(name string) bool { return name == "" || name == s.export }

// negotiate runs the option haggling; nil once the client has entered
// transmission, else how the connection ends.
func (s *nbdServer) negotiate(conn net.Conn) (*nbdEnd, error) {
	hello := make([]byte, 18)
	binary.BigEndian.PutUint64(hello, nbdMagic)
	binary.BigEndian.PutUint64(hello[8:], nbdIHaveOpt)
	binary.BigEndian.PutUint16(hello[16:], nbdFlagFixedNewstyle|nbdFlagNoZeroes)
	if _, err := conn.Write(hello); err != nil {
		return nil, err
	}
	four := make([]byte, 4)
	if err := readFull(conn, four); err != nil {
		return nil, err
	}
	clientFlags := binary.BigEndian.Uint32(four)
	if clientFlags&uint32(nbdFlagFixedNewstyle) == 0 || clientFlags&^uint32(nbdFlagFixedNewstyle|nbdFlagNoZeroes) != 0 {
		s.log("client flags refused")
		end := nbdProtocolError
		return &end, nil
	}
	noZeroes := clientFlags&uint32(nbdFlagNoZeroes) != 0
	head := make([]byte, 16)
	for {
		if err := readFull(conn, head); err != nil {
			return nil, err
		}
		if binary.BigEndian.Uint64(head) != nbdIHaveOpt {
			s.log("an option without the option magic")
			end := nbdProtocolError
			return &end, nil
		}
		option := binary.BigEndian.Uint32(head[8:])
		length := binary.BigEndian.Uint32(head[12:])
		if length > 4096 {
			if err := discard(conn, int64(length)); err != nil {
				return nil, err
			}
			if option == nbdOptExportName {
				end := nbdAborted
				return &end, nil
			}
			if err := optionReply(conn, option, nbdRepErrTooBig, nil); err != nil {
				return nil, err
			}
			continue
		}
		data := make([]byte, length)
		if err := readFull(conn, data); err != nil {
			return nil, err
		}
		switch option {
		case nbdOptExportName:
			// The old way in: no reply on failure but the connection closing, and
			// no block size information.
			if !s.names(string(data)) {
				s.log("NBD_OPT_EXPORT_NAME for an export this server does not have")
				end := nbdAborted
				return &end, nil
			}
			size := 10
			if !noZeroes {
				size += 124
			}
			info := make([]byte, size)
			binary.BigEndian.PutUint64(info, uint64(s.store.Length()))
			binary.BigEndian.PutUint16(info[8:], s.transmissionFlags())
			if _, err := conn.Write(info); err != nil {
				return nil, err
			}
			return nil, nil
		case nbdOptAbort:
			_ = optionReply(conn, option, nbdRepAck, nil) // the client may close first
			end := nbdAborted
			return &end, nil
		case nbdOptList:
			if length != 0 {
				if err := optionReply(conn, option, nbdRepErrInvalid, nil); err != nil {
					return nil, err
				}
				continue
			}
			name := []byte(s.export)
			entry := make([]byte, 4+len(name))
			binary.BigEndian.PutUint32(entry, uint32(len(name)))
			copy(entry[4:], name)
			if err := optionReply(conn, option, nbdRepServer, entry); err != nil {
				return nil, err
			}
			if err := optionReply(conn, option, nbdRepAck, nil); err != nil {
				return nil, err
			}
		case nbdOptInfo, nbdOptGo:
			requested, ok := parseInfoRequest(data)
			if !ok {
				if err := optionReply(conn, option, nbdRepErrInvalid, nil); err != nil {
					return nil, err
				}
				continue
			}
			if !s.names(requested) {
				if err := optionReply(conn, option, nbdRepErrUnknown, nil); err != nil {
					return nil, err
				}
				continue
			}
			exportInfo := make([]byte, 12)
			binary.BigEndian.PutUint16(exportInfo, nbdInfoExport)
			binary.BigEndian.PutUint64(exportInfo[2:], uint64(s.store.Length()))
			binary.BigEndian.PutUint16(exportInfo[10:], s.transmissionFlags())
			if err := optionReply(conn, option, nbdRepInfo, exportInfo); err != nil {
				return nil, err
			}
			// Sent whether asked for or not: requests that are not whole sectors
			// are refused either way.
			blocks := make([]byte, 14)
			binary.BigEndian.PutUint16(blocks, nbdInfoBlockSize)
			binary.BigEndian.PutUint32(blocks[2:], uint32(s.store.SectorSize()))
			minimum := s.store.SectorSize()
			if minimum < 4096 {
				minimum = 4096
			}
			binary.BigEndian.PutUint32(blocks[6:], uint32(minimum))
			binary.BigEndian.PutUint32(blocks[10:], nbdMaxRequest)
			if err := optionReply(conn, option, nbdRepInfo, blocks); err != nil {
				return nil, err
			}
			if err := optionReply(conn, option, nbdRepAck, nil); err != nil {
				return nil, err
			}
			if option == nbdOptGo {
				return nil, nil
			}
		default:
			if err := optionReply(conn, option, nbdRepErrUnsup, nil); err != nil {
				return nil, err
			}
		}
	}
}

// parseInfoRequest reads NBD_OPT_INFO and NBD_OPT_GO: name length, name, count of
// information requests, the requests.
func parseInfoRequest(data []byte) (string, bool) {
	if len(data) < 6 {
		return "", false
	}
	nameLength := int(binary.BigEndian.Uint32(data))
	if nameLength > len(data)-6 {
		return "", false
	}
	count := int(binary.BigEndian.Uint16(data[4+nameLength:]))
	if len(data) != 6+nameLength+2*count {
		return "", false
	}
	return string(data[4 : 4+nameLength]), true
}

func optionReply(w io.Writer, option, typ uint32, data []byte) error {
	reply := make([]byte, 20+len(data))
	binary.BigEndian.PutUint64(reply, nbdOptReplyMagic)
	binary.BigEndian.PutUint32(reply[8:], option)
	binary.BigEndian.PutUint32(reply[12:], typ)
	binary.BigEndian.PutUint32(reply[16:], uint32(len(data)))
	copy(reply[20:], data)
	_, err := w.Write(reply)
	return err
}

func discard(r io.Reader, length int64) error {
	sink := make([]byte, 1<<16)
	for length > 0 {
		n := int64(len(sink))
		if length < n {
			n = length
		}
		if err := readFull(r, sink[:n]); err != nil {
			return err
		}
		length -= n
	}
	return nil
}

// ---- transmission ----

// check is why a request is refused before it reaches the store, or 0.
func (s *nbdServer) check(typ uint16, offset uint64, length uint32) uint32 {
	switch typ {
	case nbdCmdRead, nbdCmdWrite:
		if length == 0 || length > nbdMaxRequest {
			return nbdEINVAL
		}
		sector := uint64(s.store.SectorSize())
		if offset%sector != 0 || uint64(length)%sector != 0 {
			return nbdEINVAL
		}
		if offset > uint64(s.store.Length()) || uint64(length) > uint64(s.store.Length())-offset {
			return nbdEINVAL
		}
		if typ == nbdCmdWrite && s.store.ReadOnly() {
			return nbdEPERM
		}
		return 0
	case nbdCmdFlush:
		return 0
	}
	// Commands this server did not offer (trim, write zeroes, cache, block
	// status) and unknown ones.
	return nbdEINVAL
}

type nbdRequest struct {
	typ    uint16
	flags  uint16
	handle uint64
	offset uint64
	length uint32
}

func (s *nbdServer) transmit(conn net.Conn) nbdEnd {
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopping := func() {
		stopOnce.Do(func() { close(stop) })
	}
	defer stopping()

	var sendMu sync.Mutex
	reply := func(handle uint64, errCode uint32, data []byte) error {
		header := make([]byte, 16)
		binary.BigEndian.PutUint32(header, nbdSimpleReply)
		binary.BigEndian.PutUint32(header[4:], errCode)
		binary.BigEndian.PutUint64(header[8:], handle)
		if errCode != 0 {
			s.errors.Add(1)
		}
		// Not cancelled half way: a reply cut short would leave the stream out of
		// step. Closing the connection ends a stuck write.
		sendMu.Lock()
		defer sendMu.Unlock()
		if _, err := conn.Write(header); err != nil {
			return err
		}
		if len(data) > 0 {
			if _, err := conn.Write(data); err != nil {
				return err
			}
		}
		return nil
	}

	slots := make(chan struct{}, nbdMaxInFlight)
	budget := make(chan struct{}, nbdBudgetMiB)
	var running sync.WaitGroup
	gone := false
	var goneMu sync.Mutex

	execute := func(req nbdRequest, buf []byte) {
		defer running.Done()
		defer func() { <-slots }()
		if buf != nil {
			units := (len(buf) + (1 << 20) - 1) >> 20
			defer func() {
				for i := 0; i < units; i++ {
					<-budget
				}
			}()
		}
		var errCode uint32
		var out []byte
		switch req.typ {
		case nbdCmdRead:
			if err := s.store.ReadAt(int64(req.offset), buf); err != nil {
				errCode = nbdEIO
				s.log("read at " + itoa(int(req.offset)) + ": " + err.Error())
				var goneErr *diskGoneError
				if errors.As(err, &goneErr) {
					goneMu.Lock()
					gone = true
					goneMu.Unlock()
				}
			} else {
				s.reads.Add(1)
				s.readBytes.Add(int64(len(buf)))
				out = buf
			}
		case nbdCmdWrite:
			if err := s.store.WriteAt(int64(req.offset), buf); err != nil {
				errCode = nbdEIO
				s.log("write at " + itoa(int(req.offset)) + ": " + err.Error())
			} else {
				if req.flags&nbdCmdFua != 0 {
					if err := s.store.Flush(); err != nil {
						errCode = nbdEIO
					}
				}
				s.writes.Add(1)
				s.writtenBytes.Add(int64(len(buf)))
			}
		case nbdCmdFlush:
			if err := s.store.Flush(); err != nil {
				errCode = nbdEIO
			}
			s.flushes.Add(1)
		}
		_ = reply(req.handle, errCode, out)
		goneMu.Lock()
		isGone := gone
		goneMu.Unlock()
		if isGone {
			stopping()
		}
	}

	var end nbdEnd
	header := make([]byte, 28)
	for {
		if err := readFull(conn, header); err != nil {
			end = nbdClosed
			break
		}
		if binary.BigEndian.Uint32(header) != nbdRequestMagic {
			s.log("a request without the request magic")
			end = nbdProtocolError
			break
		}
		req := nbdRequest{
			flags:  binary.BigEndian.Uint16(header[4:]),
			typ:    binary.BigEndian.Uint16(header[6:]),
			handle: binary.BigEndian.Uint64(header[8:]),
			offset: binary.BigEndian.Uint64(header[16:]),
			length: binary.BigEndian.Uint32(header[24:]),
		}
		if req.typ == nbdCmdDisc {
			end = nbdDisconnected
			break
		}
		if refused := s.check(req.typ, req.offset, req.length); refused != 0 {
			if req.typ == nbdCmdWrite {
				if err := discard(conn, int64(req.length)); err != nil {
					end = nbdClosed
					break
				}
			}
			if err := reply(req.handle, refused, nil); err != nil {
				end = nbdClosed
				break
			}
			continue
		}
		slots <- struct{}{}
		var buf []byte
		if req.typ == nbdCmdRead || req.typ == nbdCmdWrite {
			units := (int(req.length) + (1 << 20) - 1) >> 20
			for i := 0; i < units; i++ {
				budget <- struct{}{}
			}
			buf = make([]byte, req.length)
			if req.typ == nbdCmdWrite {
				if err := readFull(conn, buf); err != nil {
					<-slots
					end = nbdClosed
					break
				}
			}
		}
		running.Add(1)
		go execute(req, buf)
	}

	// After a goodbye the requests still running are finished and answered before
	// the connection closes, as the protocol asks; in every other case there is
	// nobody to answer, so the stream closes first and they end.
	if end != nbdDisconnected {
		stopping()
		_ = conn.Close()
	}
	waited := make(chan struct{})
	go func() {
		running.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(30 * time.Second):
		s.log("requests did not finish")
	}
	goneMu.Lock()
	isGone := gone
	goneMu.Unlock()
	if isGone {
		return nbdDiskGone
	}
	return end
}
