//go:build windows

package webcam

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const (
	defaultJPEGQuality float32 = 0.55
	cameraCloseTimeout         = 3 * time.Second
)

func platformSupported() bool { return mediaFoundationAvailable() }

func isIRCameraName(name string) bool {
	low := strings.ToLower(name)
	return strings.Contains(low, "ir camera") || strings.Contains(low, "infrared") || strings.Contains(low, "depth")
}

func enumActivateObjects() ([]*comObj, uintptr, error) {
	var attrs *comObj
	hr, _, _ := procMFCreateAttrs.Call(uintptr(unsafe.Pointer(&attrs)), 1)
	if err := checkHR("MFCreateAttributes", hr); err != nil {
		return nil, 0, err
	}
	defer comRelease(attrs)

	if err := mfAttrSetGUID(attrs, &guidSourceType, &guidSourceTypeVidCap); err != nil {
		return nil, 0, err
	}
	var ppDevices **comObj
	var count uint32
	hr, _, _ = procMFEnumDevSources.Call(
		uintptr(unsafe.Pointer(attrs)),
		uintptr(unsafe.Pointer(&ppDevices)),
		uintptr(unsafe.Pointer(&count)),
	)
	if err := checkHR("MFEnumDeviceSources", hr); err != nil {
		return nil, 0, err
	}
	rawArr := uintptr(unsafe.Pointer(ppDevices))
	if count == 0 || ppDevices == nil {
		if rawArr != 0 {
			_, _, _ = procCoTaskMemFree.Call(rawArr)
		}
		return nil, 0, nil
	}
	objs := make([]*comObj, count)
	copy(objs, unsafe.Slice(ppDevices, count))
	return objs, rawArr, nil
}

func listPlatformCameras() ([]CameraDevice, error) {
	if !platformSupported() {
		return nil, errors.ErrUnsupported
	}
	type result struct {
		cams []CameraDevice
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		restore := promoteCameraThread()
		defer restore()
		cleanup, err := initCOMAndMF()
		if err != nil {
			ch <- result{err: err}
			return
		}
		defer cleanup()

		objs, rawArr, err := enumActivateObjects()
		if err != nil {
			ch <- result{err: err}
			return
		}
		if rawArr != 0 {
			defer procCoTaskMemFree.Call(rawArr)
		}
		cams := make([]CameraDevice, 0, len(objs))
		for _, act := range objs {
			name := mfAttrGetString(act, &guidFriendlyName)
			link := mfAttrGetString(act, &guidSymbolicLink)
			id := link
			if id == "" {
				id = name
			}
			cams = append(cams, CameraDevice{ID: id, Name: name, IsIR: isIRCameraName(name)})
			comRelease(act)
		}
		ch <- result{cams: cams}
	}()
	r := <-ch
	return r.cams, r.err
}

func selectCameraIndex(objs []*comObj, deviceID string) (int, error) {
	cams := make([]CameraDevice, len(objs))
	for i, act := range objs {
		name := mfAttrGetString(act, &guidFriendlyName)
		link := mfAttrGetString(act, &guidSymbolicLink)
		id := link
		if id == "" {
			id = name
		}
		cams[i] = CameraDevice{ID: id, Name: name, IsIR: isIRCameraName(name)}
	}
	return selectCameraByID(cams, deviceID)
}

type encJob struct {
	rawSeq uint64
	frame  []byte
}

// latestFrameSlot implements a single-slot latest-frame-wins handoff with a
// bounded reusable buffer pool so slow encoding never builds stale frame lag.
type latestFrameSlot struct {
	mu      sync.Mutex
	pending encJob
	closed  bool
	notify  chan struct{}
	free    chan []byte
}

func newLatestFrameSlot(poolSize int) *latestFrameSlot {
	if poolSize < 2 {
		poolSize = 2
	}
	free := make(chan []byte, poolSize)
	for range poolSize {
		free <- nil
	}
	return &latestFrameSlot{notify: make(chan struct{}, 1), free: free}
}

func (s *latestFrameSlot) acquireBuffer(size int) []byte {
	var buf []byte
	select {
	case buf = <-s.free:
	default:
		s.mu.Lock()
		if s.pending.frame != nil {
			buf = s.pending.frame
			s.pending.frame = nil
		}
		s.mu.Unlock()
	}
	if cap(buf) < size {
		return make([]byte, size)
	}
	return buf[:size]
}

func (s *latestFrameSlot) releaseBuffer(buf []byte) {
	if buf == nil {
		return
	}
	select {
	case s.free <- buf:
	default:
	}
}

func (s *latestFrameSlot) push(job encJob) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.releaseBuffer(job.frame)
		return
	}
	stale := s.pending.frame
	s.pending = job
	s.mu.Unlock()
	s.releaseBuffer(stale)
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *latestFrameSlot) pop(ctx context.Context) (encJob, bool) {
	for {
		s.mu.Lock()
		if s.pending.frame != nil {
			job := s.pending
			s.pending = encJob{}
			s.mu.Unlock()
			return job, true
		}
		if s.closed {
			s.mu.Unlock()
			return encJob{}, false
		}
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return encJob{}, false
		case <-s.notify:
		}
	}
}

func (s *latestFrameSlot) close() {
	s.mu.Lock()
	s.closed = true
	stale := s.pending.frame
	s.pending = encJob{}
	s.mu.Unlock()
	s.releaseBuffer(stale)
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func subtypeName(g guid) string {
	switch g {
	case guidVideoMJPG:
		return "MJPG"
	case guidVideoNV12:
		return "NV12"
	case guidVideoYUY2:
		return "YUY2"
	default:
		return ""
	}
}

func enumerateNativeModes(reader *comObj) []nativeVideoMode {
	var modes []nativeVideoMode
	for idx := uint32(0); idx < 256; idx++ {
		var mt *comObj
		hr := comCall(reader, 5, mfFirstVideoStream, uintptr(idx), uintptr(unsafe.Pointer(&mt)))
		if uint32(hr) == hrNoMoreTypes || int32(uint32(hr)) < 0 || mt == nil {
			break
		}
		sub, err1 := mfAttrGetGUID(mt, &guidMTSubtype)
		fsize, err2 := mfAttrGetUINT64(mt, &guidMTFrameSize)
		frate, _ := mfAttrGetUINT64(mt, &guidMTFrameRate)
		comRelease(mt)
		if err1 != nil || err2 != nil {
			continue
		}
		name := subtypeName(sub)
		if name == "" {
			continue
		}
		w, h := int(fsize>>32), int(fsize&0xFFFFFFFF)
		fps := 30.0
		if den := uint32(frate & 0xFFFFFFFF); den > 0 {
			fps = float64(uint32(frate>>32)) / float64(den)
		}
		modes = append(modes, nativeVideoMode{index: idx, fmtName: name, w: w, h: h, fps: fps})
	}
	return modes
}

func createConfiguredReader(mediaSource *comObj, advanced bool) (*comObj, error) {
	readerAttrs, err := createSourceReaderAttrs(true, true, true, !advanced, advanced)
	if err != nil {
		return nil, err
	}
	defer comRelease(readerAttrs)

	var reader *comObj
	hr, _, _ := procMFCreateSrcReader.Call(
		uintptr(unsafe.Pointer(mediaSource)),
		uintptr(unsafe.Pointer(readerAttrs)),
		uintptr(unsafe.Pointer(&reader)),
	)
	if err := checkHR("MFCreateSourceReaderFromMediaSource", hr); err != nil {
		return nil, err
	}
	return reader, nil
}

func configureReaderRGB32(reader *comObj, outW, outH int) (int32, error) {
	stride := int32(outW * 4)
	var rgbMT *comObj
	hr, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&rgbMT)))
	if err := checkHR("MFCreateMediaType", hr); err != nil {
		return 0, err
	}
	err := mfAttrSetGUID(rgbMT, &guidMTMajorType, &guidMediaTypeVideo)
	if err == nil {
		err = mfAttrSetGUID(rgbMT, &guidMTSubtype, &guidVideoRGB32)
	}
	if err == nil {
		fsize := (uint64(uint32(outW)) << 32) | uint64(uint32(outH))
		err = mfAttrSetUINT64(rgbMT, &guidMTFrameSize, fsize)
	}
	if err != nil {
		comRelease(rgbMT)
		return 0, err
	}
	hr = comCall(reader, 7, mfFirstVideoStream, 0, uintptr(unsafe.Pointer(rgbMT)))
	comRelease(rgbMT)
	if err := checkHR("SetCurrentMediaType(RGB32)", hr); err != nil {
		return 0, err
	}
	var actualMT *comObj
	hr = comCall(reader, 6, mfFirstVideoStream, uintptr(unsafe.Pointer(&actualMT)))
	if int32(uint32(hr)) >= 0 && actualMT != nil {
		if s, err := mfAttrGetUINT32(actualMT, &guidMTDefaultStride); err == nil && s != 0 {
			stride = int32(s)
		}
		comRelease(actualMT)
	}
	return stride, nil
}

type cameraStream struct {
	cancel       context.CancelFunc
	done         chan struct{}
	logf         func(string, ...any)
	mu           sync.RWMutex
	latest       []byte
	latestRawSeq uint64
	seq          atomic.Uint64
	notify       chan struct{}
}

func (c *cameraStream) waitNextFrame(ctx context.Context, lastSeq uint64) (uint64, []byte) {
	for {
		if seq := c.seq.Load(); seq > lastSeq {
			c.mu.RLock()
			buf := c.latest
			c.mu.RUnlock()
			if len(buf) > 0 {
				return seq, buf
			}
		}
		select {
		case <-ctx.Done():
			return lastSeq, nil
		case <-c.done:
			return lastSeq, nil
		case <-c.notify:
		}
	}
}

func (c *cameraStream) close() {
	if c == nil {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	if c.done != nil {
		t := time.NewTimer(cameraCloseTimeout)
		defer t.Stop()
		select {
		case <-c.done:
		case <-t.C:
			if c.logf != nil {
				c.logf("webcam: timed out waiting %s for capture thread to stop", cameraCloseTimeout)
			}
		}
	}
}

func openCameraStream(parent context.Context, deviceID string, wantW, wantH int, logf func(string, ...any)) (*cameraStream, error) {
	if !platformSupported() {
		return nil, errors.ErrUnsupported
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	cs := &cameraStream{cancel: cancel, done: done, logf: logf, notify: make(chan struct{}, 1)}
	ready := make(chan error, 1)

	go func() {
		defer close(done)
		restore := promoteCameraThread()
		defer restore()

		cleanup, err := initCOMAndMF()
		if err != nil {
			ready <- err
			return
		}
		defer cleanup()

		objs, rawArr, err := enumActivateObjects()
		if err != nil {
			ready <- err
			return
		}
		if rawArr != 0 {
			defer procCoTaskMemFree.Call(rawArr)
		}
		chosen, err := selectCameraIndex(objs, deviceID)
		if err != nil {
			for _, act := range objs {
				comRelease(act)
			}
			ready <- err
			return
		}
		var chosenAct *comObj
		for i, act := range objs {
			if i == chosen {
				chosenAct = act
			} else {
				comRelease(act)
			}
		}
		defer comRelease(chosenAct)
		camName := mfAttrGetString(chosenAct, &guidFriendlyName)

		var mediaSource *comObj
		hr := comCall(chosenAct, 33, uintptr(unsafe.Pointer(&iidIMFMediaSource)), uintptr(unsafe.Pointer(&mediaSource)))
		if err := checkHR("IMFActivate::ActivateObject", hr); err != nil {
			ready <- err
			return
		}
		defer func() {
			_ = comCall(mediaSource, 12)
			comRelease(mediaSource)
		}()

		reader, err := createConfiguredReader(mediaSource, false)
		if err != nil {
			ready <- err
			return
		}
		defer func() {
			if reader != nil {
				comRelease(reader)
			}
		}()
		ensureAutoExposureOnStart(mediaSource, logf)

		mode, ok := selectBestNativeMode(enumerateNativeModes(reader), wantW, wantH)
		if !ok {
			ready <- errors.New("no supported MJPG/NV12/YUY2 camera mode found")
			return
		}
		outW, outH := wantW, wantH
		needsResize := mode.w != wantW || mode.h != wantH
		if needsResize {
			advReader, advErr := createConfiguredReader(mediaSource, true)
			if advErr == nil {
				comRelease(reader)
				reader = advReader
			} else {
				if logf != nil {
					logf("webcam: advanced video processing unavailable (%v); falling back to native %dx%d", advErr, mode.w, mode.h)
				}
				outW, outH = mode.w, mode.h
				needsResize = false
			}
		}

		var mt *comObj
		hr = comCall(reader, 5, mfFirstVideoStream, uintptr(mode.index), uintptr(unsafe.Pointer(&mt)))
		if err := checkHR("GetNativeMediaType", hr); err != nil {
			ready <- err
			return
		}
		hr = comCall(reader, 7, mfFirstVideoStream, 0, uintptr(unsafe.Pointer(mt)))
		comRelease(mt)
		if err := checkHR("SetCurrentMediaType(native)", hr); err != nil {
			ready <- err
			return
		}

		stride, err := configureReaderRGB32(reader, outW, outH)
		if err != nil {
			ready <- err
			return
		}

		slot := newLatestFrameSlot(3)
		encReady := make(chan error, 1)
		var encWG sync.WaitGroup
		encWG.Add(1)
		go func() {
			defer encWG.Done()
			cs.runEncoderLoop(ctx, slot, outW, outH, stride, encReady, logf)
		}()
		defer func() {
			slot.close()
			encWG.Wait()
		}()
		if err := <-encReady; err != nil {
			ready <- err
			return
		}
		if logf != nil {
			logf("webcam: opened %q native=%dx%d@%.1ffps/%s out=%dx%d/RGB32 (resize=%v stride=%d)",
				camName, mode.w, mode.h, mode.fps, mode.fmtName, outW, outH, needsResize, stride)
		}
		ready <- nil
		interruptDone := make(chan struct{})
		stopInterrupt := context.AfterFunc(ctx, func() {
			defer close(interruptDone)
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
			if int32(uint32(hr)) >= 0 {
				defer procCoUninitialize.Call()
			}
			_ = comCall(mediaSource, 12)
		})
		defer func() {
			if !stopInterrupt() {
				<-interruptDone
			}
		}()
		cs.runReadLoop(ctx, reader, slot)
		if logf != nil {
			logf("webcam: closed %q (LED off)", camName)
		}
	}()

	if err := <-ready; err != nil {
		cancel()
		<-done
		return nil, err
	}
	return cs, nil
}

func (c *cameraStream) runEncoderLoop(ctx context.Context, slot *latestFrameSlot, outW, outH int, stride int32, ready chan<- error, logf func(string, ...any)) {
	restore := promoteCameraThread()
	defer restore()
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	comInit := int32(uint32(hr)) >= 0
	if !comInit && uint32(hr) != hrRPCChangedMode {
		ready <- checkHR("CoInitializeEx(WIC)", hr)
		return
	}
	if comInit {
		defer procCoUninitialize.Call()
	}
	wic, err := NewWICJPEGEncoder(defaultJPEGQuality)
	if err != nil {
		ready <- err
		return
	}
	defer wic.Close()
	ready <- nil

	for {
		job, ok := slot.pop(ctx)
		if !ok {
			return
		}
		jpg, err := wic.EncodeBGR32(job.frame, outW, outH, stride)
		if err != nil && logf != nil && ctx.Err() == nil {
			logf("webcam: wic encode error: %v", err)
		}
		slot.releaseBuffer(job.frame)
		if len(jpg) > 4 {
			c.mu.Lock()
			if job.rawSeq > c.latestRawSeq {
				c.latestRawSeq = job.rawSeq
				c.latest = jpg
			}
			c.mu.Unlock()
			c.seq.Add(1)
			select {
			case c.notify <- struct{}{}:
			default:
			}
		}
	}
}

func (c *cameraStream) runReadLoop(ctx context.Context, reader *comObj, slot *latestFrameSlot) {
	var rawSeq uint64
	for ctx.Err() == nil {
		var actualIdx, flags uint32
		var timestamp int64
		var sample *comObj
		hr := comCall(reader, 9, mfFirstVideoStream, 0,
			uintptr(unsafe.Pointer(&actualIdx)),
			uintptr(unsafe.Pointer(&flags)),
			uintptr(unsafe.Pointer(&timestamp)),
			uintptr(unsafe.Pointer(&sample)))
		if int32(uint32(hr)) < 0 || (flags&mfStreamFlagEOS) != 0 {
			if int32(uint32(hr)) < 0 && ctx.Err() == nil && c.logf != nil {
				c.logf("webcam: %v", checkHR("IMFSourceReader::ReadSample", hr))
			}
			if sample != nil {
				comRelease(sample)
			}
			return
		}
		if sample == nil || (flags&mfStreamFlagTick) != 0 {
			if sample != nil {
				comRelease(sample)
			}
			continue
		}
		var mediaBuf *comObj
		hr = comCall(sample, 41, uintptr(unsafe.Pointer(&mediaBuf)))
		comRelease(sample)
		if int32(uint32(hr)) < 0 || mediaBuf == nil {
			continue
		}
		var dataPtr *byte
		var maxLen, curLen uint32
		hr = comCall(mediaBuf, 3,
			uintptr(unsafe.Pointer(&dataPtr)),
			uintptr(unsafe.Pointer(&maxLen)),
			uintptr(unsafe.Pointer(&curLen)))
		if int32(uint32(hr)) >= 0 && dataPtr != nil && curLen > 0 {
			dst := slot.acquireBuffer(int(curLen))
			copy(dst, unsafe.Slice(dataPtr, curLen))
			_ = comCall(mediaBuf, 4)
			comRelease(mediaBuf)
			rawSeq++
			slot.push(encJob{rawSeq: rawSeq, frame: dst})
			continue
		}
		comRelease(mediaBuf)
	}
}

type cameraFrameSource struct {
	deviceID string
	logf     func(string, ...any)

	mu     sync.Mutex
	stream *cameraStream
}

func newPlatformFrameSource(deviceID string, logf func(string, ...any)) FrameSource {
	return &cameraFrameSource{deviceID: deviceID, logf: logf}
}

func (s *cameraFrameSource) Open(ctx context.Context, frameIdx uint8) error {
	s.Close()
	w, h := int(frameWidth(frameIdx)), int(frameHeight(frameIdx))
	st, err := openCameraStream(ctx, s.deviceID, w, h, s.logf)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.stream = st
	s.mu.Unlock()
	return nil
}

func (s *cameraFrameSource) WaitNextFrame(ctx context.Context, lastSeq uint64, _ uint8) (uint64, []byte) {
	s.mu.Lock()
	st := s.stream
	s.mu.Unlock()
	if st == nil {
		return lastSeq, nil
	}
	return st.waitNextFrame(ctx, lastSeq)
}

func (s *cameraFrameSource) Close() {
	s.mu.Lock()
	st := s.stream
	s.stream = nil
	s.mu.Unlock()
	if st != nil {
		st.close()
	}
}
