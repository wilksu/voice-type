package hotkey

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"voice-type/internal/config"
	"voice-type/internal/logger"
)

const (
	evKey     = 0x01
	keyMax    = 0x2ff
	evIOCGBit = 0x20
	evIOCGName = 0x06
)

var keyCodes = map[string]uint16{
	"KEY_LEFTCTRL":   29,
	"KEY_LEFTSHIFT":  42,
	"KEY_RIGHTSHIFT": 54,
	"KEY_LEFTALT":    56,
	"KEY_SPACE":      57,
	"KEY_CAPSLOCK":   58,
	"KEY_F1":         59,
	"KEY_F2":         60,
	"KEY_F3":         61,
	"KEY_F4":         62,
	"KEY_F5":         63,
	"KEY_F6":         64,
	"KEY_F7":         65,
	"KEY_F8":         66,
	"KEY_F9":         67,
	"KEY_F10":        68,
	"KEY_SCROLLLOCK": 70,
	"KEY_F11":        87,
	"KEY_F12":        88,
	"KEY_RIGHTCTRL":  97,
	"KEY_SYSRQ":      99,
	"KEY_RIGHTALT":   100,
	"KEY_HOME":       102,
	"KEY_PAGEUP":     104,
	"KEY_END":        107,
	"KEY_PAGEDOWN":   109,
	"KEY_INSERT":     110,
	"KEY_DELETE":     111,
	"KEY_PAUSE":      119,
	"KEY_LEFTMETA":   125,
	"KEY_RIGHTMETA":  126,
	"KEY_MENU":       127,
	"KEY_F13":        183,
	"KEY_F14":        184,
	"KEY_F15":        185,
	"KEY_F16":        186,
	"KEY_F17":        187,
	"KEY_F18":        188,
	"KEY_F19":        189,
	"KEY_F20":        190,
	"KEY_F21":        191,
	"KEY_F22":        192,
	"KEY_F23":        193,
	"KEY_F24":        194,
}

var trackedModifiers = map[uint16]string{
	29:  "KEY_LEFTCTRL",
	42:  "KEY_LEFTSHIFT",
	54:  "KEY_RIGHTSHIFT",
	56:  "KEY_LEFTALT",
	97:  "KEY_RIGHTCTRL",
	100: "KEY_RIGHTALT",
	125: "KEY_LEFTMETA",
	126: "KEY_RIGHTMETA",
}

type inputEvent struct {
	Sec   int64
	Usec  int64
	Type  uint16
	Code  uint16
	Value int32
}

func ResolveKeycode(name string) (uint16, error) {
	norm := strings.ToUpper(strings.TrimSpace(name))
	if !strings.HasPrefix(norm, "KEY_") {
		norm = "KEY_" + norm
	}
	code, ok := keyCodes[norm]
	if !ok {
		return 0, fmt.Errorf("unknown evdev key name: %q", name)
	}
	return code, nil
}

func ioctlEviocgbit(ev, length uintptr) uintptr {
	return (2 << 30) | (length << 16) | ('E' << 8) | (evIOCGBit + ev)
}

func ioctlEviocgname(length uintptr) uintptr {
	return (2 << 30) | (length << 16) | ('E' << 8) | evIOCGName
}

func ReadDeviceName(fd int) string {
	var buf [256]byte
	r1, _, errno := unix.Syscall(
		unix.SYS_IOCTL,
		uintptr(fd),
		ioctlEviocgname(uintptr(len(buf))),
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if errno != 0 {
		return ""
	}
	n := int(r1)
	if n <= 0 || n > len(buf) {
		n = len(buf)
	}
	b := buf[:n]
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		b = b[:idx]
	}
	return strings.TrimSpace(string(b))
}

func isVirtualFeedbackDevice(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "ydotool")
}

type deviceIdentity struct {
	dev  uint64
	ino  uint64
	rdev uint64
}

func statDeviceIdentity(path string) (deviceIdentity, bool) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return deviceIdentity{}, false
	}
	return deviceIdentity{
		dev:  uint64(st.Dev),
		ino:  uint64(st.Ino),
		rdev: uint64(st.Rdev),
	}, true
}

func fileDeviceIdentity(f *os.File) (deviceIdentity, bool) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return deviceIdentity{}, false
	}
	return deviceIdentity{
		dev:  uint64(st.Dev),
		ino:  uint64(st.Ino),
		rdev: uint64(st.Rdev),
	}, true
}

type deviceProbeFunc func(path string, target uint16) (f *os.File, name string, id deviceIdentity, supported bool, err error)

func defaultProbeDevice(path string, target uint16) (*os.File, string, deviceIdentity, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, "", deviceIdentity{}, false, err
	}
	id, _ := fileDeviceIdentity(f)
	name := ReadDeviceName(int(f.Fd()))
	if isVirtualFeedbackDevice(name) || !deviceSupportsKey(int(f.Fd()), target) {
		_ = f.Close()
		return nil, name, id, false, nil
	}
	return f, name, id, true, nil
}

func deviceSupportsKey(fd int, target uint16) bool {
	var evBits [4]byte
	_, _, errno := unix.Syscall(
		unix.SYS_IOCTL,
		uintptr(fd),
		ioctlEviocgbit(0, uintptr(len(evBits))),
		uintptr(unsafe.Pointer(&evBits[0])),
	)
	if errno != 0 || (evBits[0]&(1<<evKey)) == 0 {
		return false
	}

	var keyBits [(keyMax + 7) / 8]byte
	_, _, errno = unix.Syscall(
		unix.SYS_IOCTL,
		uintptr(fd),
		ioctlEviocgbit(evKey, uintptr(len(keyBits))),
		uintptr(unsafe.Pointer(&keyBits[0])),
	)
	if errno != 0 {
		return false
	}
	return (keyBits[target/8] & (1 << (target % 8))) != 0
}

func FindKeyboardDevices(target uint16) []*os.File {
	paths, _ := filepath.Glob("/dev/input/event*")
	sort.Strings(paths)
	var files []*os.File
	for _, p := range paths {
		f, _, _, supported, err := defaultProbeDevice(p, target)
		if err != nil || !supported || f == nil {
			continue
		}
		files = append(files, f)
	}
	return files
}

type activeDevice struct {
	path string
	id   deviceIdentity
	name string
}

type EvdevListener struct {
	cfg        config.HotkeyConfig
	targetCode uint16
	onStart    func() bool
	onStop     func()

	mu             sync.Mutex
	isActive       bool
	toggleStopping bool
	enabled        bool
	stopCh         chan struct{}
	activeDevs     map[int]activeDevice
	nextDevIdx     int
	heldByDev      map[int]map[uint16]bool
	releaseCh      chan struct{}
	actionCh       chan bool
	asyncDispatch  bool
	discoverDir    string
	rescanInterval time.Duration
	probeDevice    deviceProbeFunc
}

func NewEvdevListener(cfg config.HotkeyConfig, onStart func() bool, onStop func()) (*EvdevListener, error) {
	code, err := ResolveKeycode(cfg.Key)
	if err != nil {
		return nil, err
	}
	return &EvdevListener{
		cfg:            cfg,
		targetCode:     code,
		onStart:        onStart,
		onStop:         onStop,
		enabled:        true,
		stopCh:         make(chan struct{}),
		activeDevs:     make(map[int]activeDevice),
		heldByDev:      make(map[int]map[uint16]bool),
		releaseCh:      make(chan struct{}),
		discoverDir:    "/dev/input",
		rescanInterval: 2 * time.Second,
		probeDevice:    defaultProbeDevice,
	}, nil
}

func (l *EvdevListener) SetEnabled(enabled bool) {
	l.mu.Lock()
	l.enabled = enabled
	if !enabled {
		l.isActive = false
		l.toggleStopping = false
	}
	l.mu.Unlock()
}

func (l *EvdevListener) SetMode(mode string) {
	l.mu.Lock()
	l.cfg.Mode = mode
	l.isActive = false
	l.toggleStopping = false
	l.mu.Unlock()
}

// ResetActive clears the active recording state (e.g. when start fails or max duration hits).
func (l *EvdevListener) ResetActive() {
	l.mu.Lock()
	l.isActive = false
	l.toggleStopping = false
	l.mu.Unlock()
}

func (l *EvdevListener) keyLabel(code uint16) string {
	if name, ok := trackedModifiers[code]; ok {
		return name
	}
	if code == l.targetCode {
		return l.cfg.Key
	}
	return fmt.Sprintf("KEY_%d", code)
}

func (l *EvdevListener) notifyReleaseLocked() {
	close(l.releaseCh)
	l.releaseCh = make(chan struct{})
}

func (l *EvdevListener) heldKeysLocked() []string {
	seen := make(map[string]bool)
	for _, m := range l.heldByDev {
		for code := range m {
			seen[l.keyLabel(code)] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// HeldKeys returns any tracked modifier keys or target hotkey currently held down.
func (l *EvdevListener) HeldKeys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.heldKeysLocked()
}

// WaitModifiersReleased waits up to timeout for the hotkey and modifier keys
// (Ctrl/Shift/Alt/Meta) to be physically released before injecting Ctrl+V.
func (l *EvdevListener) WaitModifiersReleased(timeout time.Duration) ([]string, bool) {
	deadline := time.Now().Add(timeout)
	for {
		l.mu.Lock()
		held := l.heldKeysLocked()
		ch := l.releaseCh
		l.mu.Unlock()
		if len(held) == 0 {
			return nil, true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return held, false
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ch:
			timer.Stop()
		case <-l.stopCh:
			timer.Stop()
			return held, false
		case <-timer.C:
			l.mu.Lock()
			held = l.heldKeysLocked()
			l.mu.Unlock()
			return held, len(held) == 0
		}
	}
}

func (l *EvdevListener) scanAndAttach(ignored map[string]deviceIdentity, initial bool, wg *sync.WaitGroup, rescanCh chan struct{}) []string {
	dir := l.discoverDir
	if dir == "" {
		dir = "/dev/input"
	}
	probe := l.probeDevice
	if probe == nil {
		probe = defaultProbeDevice
	}

	paths, _ := filepath.Glob(filepath.Join(dir, "event*"))
	sort.Strings(paths)

	present := make(map[string]bool, len(paths))
	for _, p := range paths {
		present[p] = true
	}
	for p := range ignored {
		if !present[p] {
			delete(ignored, p)
		}
	}

	var attachedNames []string
	for _, p := range paths {
		select {
		case <-l.stopCh:
			return attachedNames
		default:
		}

		id, ok := statDeviceIdentity(p)
		if !ok {
			continue
		}

		l.mu.Lock()
		alreadyActive := false
		for _, entry := range l.activeDevs {
			if entry.path == p && entry.id == id {
				alreadyActive = true
				break
			}
		}
		l.mu.Unlock()
		if alreadyActive {
			continue
		}

		if ignID, ok := ignored[p]; ok && ignID == id {
			continue
		}

		f, name, fdID, supported, err := probe(p, l.targetCode)
		if err != nil {
			if f != nil {
				_ = f.Close()
			}
			continue
		}
		effectiveID := fdID
		if effectiveID == (deviceIdentity{}) {
			effectiveID = id
		}
		if !supported || f == nil {
			if f != nil {
				_ = f.Close()
			}
			ignored[p] = effectiveID
			continue
		}

		if name == "" {
			name = "unknown"
		}
		_ = unix.SetNonblock(int(f.Fd()), true)

		l.mu.Lock()
		dup := false
		for _, entry := range l.activeDevs {
			if entry.path == p && entry.id == effectiveID {
				dup = true
				break
			}
		}
		if dup {
			l.mu.Unlock()
			_ = f.Close()
			continue
		}
		devIdx := l.nextDevIdx
		l.nextDevIdx++
		l.activeDevs[devIdx] = activeDevice{path: p, id: effectiveID, name: name}
		l.mu.Unlock()

		delete(ignored, p)
		label := fmt.Sprintf("%s(%s)", filepath.Base(p), name)
		attachedNames = append(attachedNames, label)
		if !initial {
			logger.Infof("Evdev device attached for %s: %s", l.cfg.Key, label)
		}

		wg.Add(1)
		go func(idx int, dev *os.File, devPath, devName string) {
			defer wg.Done()
			l.readDevice(idx, dev, devPath, devName, rescanCh)
		}(devIdx, f, p, name)
	}
	return attachedNames
}

func (l *EvdevListener) watchInotify(dir string, rescanCh chan struct{}) {
	if dir == "" {
		dir = "/dev/input"
	}
	ifd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		logger.Debugf("Evdev inotify init failed (using periodic rescan): %v", err)
		return
	}
	defer unix.Close(ifd)

	_, err = unix.InotifyAddWatch(ifd, dir, unix.IN_CREATE|unix.IN_ATTRIB|unix.IN_MOVED_TO)
	if err != nil {
		logger.Debugf("Evdev inotify watch failed on %s (using periodic rescan): %v", dir, err)
		return
	}

	buf := make([]byte, 4096)
	fds := []unix.PollFd{{Fd: int32(ifd), Events: unix.POLLIN}}
	for {
		select {
		case <-l.stopCh:
			return
		default:
		}

		n, err := unix.Poll(fds, 200)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			logger.Debugf("Evdev inotify poll stopped on %s: %v", dir, err)
			return
		}
		if n == 0 {
			continue
		}

		trigger := false
		for {
			readN, readErr := unix.Read(ifd, buf)
			if readErr == unix.EAGAIN || readErr == unix.EWOULDBLOCK {
				break
			}
			if readErr != nil || readN <= 0 {
				return
			}
			offset := 0
			for offset+unix.SizeofInotifyEvent <= readN {
				ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[offset]))
				nameEnd := offset + unix.SizeofInotifyEvent + int(ev.Len)
				if nameEnd > readN {
					break
				}
				if (ev.Mask & unix.IN_Q_OVERFLOW) != 0 {
					trigger = true
				} else if ev.Len > 0 {
					nameBytes := buf[offset+unix.SizeofInotifyEvent : nameEnd]
					if idx := bytes.IndexByte(nameBytes, 0); idx >= 0 {
						nameBytes = nameBytes[:idx]
					}
					if strings.HasPrefix(string(nameBytes), "event") {
						trigger = true
					}
				}
				offset = nameEnd
			}
		}
		if trigger {
			select {
			case rescanCh <- struct{}{}:
			default:
			}
		}
	}
}

func (l *EvdevListener) runAction(isStart bool) {
	if isStart {
		if l.onStart != nil && !l.onStart() {
			l.ResetActive()
		}
		return
	}
	if l.onStop != nil {
		l.onStop()
	}
}

func (l *EvdevListener) dispatchAction(isStart bool) {
	l.mu.Lock()
	async := l.asyncDispatch
	ch := l.actionCh
	l.mu.Unlock()

	if !async || ch == nil {
		l.runAction(isStart)
		return
	}
	select {
	case ch <- isStart:
	case <-l.stopCh:
	default:
	}
}

func (l *EvdevListener) Run() error {
	ignored := make(map[string]deviceIdentity)
	rescanCh := make(chan struct{}, 1)
	actionCh := make(chan bool, 16)
	dispDone := make(chan struct{})
	var wg sync.WaitGroup

	l.mu.Lock()
	l.actionCh = actionCh
	l.asyncDispatch = true
	l.mu.Unlock()

	initialNames := l.scanAndAttach(ignored, true, &wg, rescanCh)
	if len(initialNames) == 0 {
		dir := l.discoverDir
		if dir == "" {
			dir = "/dev/input"
		}
		logger.Warnf("No readable keyboard devices under %s yet for %s; waiting for hotplug", dir, l.cfg.Key)
	} else {
		logger.Infof("Listening for %s (mode=%s) on %d device(s): %s", l.cfg.Key, l.cfg.Mode, len(initialNames), strings.Join(initialNames, ", "))
	}

	go func() {
		defer close(dispDone)
		for {
			select {
			case <-l.stopCh:
				return
			case isStart := <-actionCh:
				l.runAction(isStart)
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		l.watchInotify(l.discoverDir, rescanCh)
	}()

	interval := l.rescanInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-l.stopCh:
			wg.Wait()
			<-dispDone
			return nil
		case <-rescanCh:
			l.scanAndAttach(ignored, false, &wg, rescanCh)
		case <-ticker.C:
			l.scanAndAttach(ignored, false, &wg, rescanCh)
		}
	}
}

func (l *EvdevListener) Stop() {
	select {
	case <-l.stopCh:
	default:
		close(l.stopCh)
	}
}

func (l *EvdevListener) clearDeviceHeld(devIdx int) {
	l.mu.Lock()
	wasHoldingTarget := false
	if m := l.heldByDev[devIdx]; m != nil {
		wasHoldingTarget = m[l.targetCode]
	}
	if len(l.heldByDev[devIdx]) > 0 {
		delete(l.heldByDev, devIdx)
		l.notifyReleaseLocked()
	}
	stillHoldingTarget := false
	if wasHoldingTarget {
		for _, m := range l.heldByDev {
			if m[l.targetCode] {
				stillHoldingTarget = true
				break
			}
		}
	}
	shouldStop := wasHoldingTarget && !stillHoldingTarget && l.cfg.Mode != "toggle" && l.isActive
	if shouldStop {
		l.isActive = false
	}
	l.mu.Unlock()

	if shouldStop {
		l.dispatchAction(false)
	}
}

func (l *EvdevListener) readDevice(devIdx int, dev *os.File, path, name string, rescanCh chan struct{}) {
	label := fmt.Sprintf("%s(%s)", filepath.Base(path), name)
	defer func() {
		_ = dev.Close()
		l.mu.Lock()
		delete(l.activeDevs, devIdx)
		l.mu.Unlock()
		l.clearDeviceHeld(devIdx)
		select {
		case <-l.stopCh:
		default:
			select {
			case rescanCh <- struct{}{}:
			default:
			}
		}
	}()

	var ev inputEvent
	buf := make([]byte, unsafe.Sizeof(ev))
	// Call dev.Fd() once and re-apply O_NONBLOCK because (*os.File).Fd() switches
	// pollable files (such as pipes in tests) back to blocking mode.
	fd := int(dev.Fd())
	_ = unix.SetNonblock(fd, true)
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}

	for {
		select {
		case <-l.stopCh:
			return
		default:
		}

		n, err := unix.Poll(fds, 150)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			logger.Warnf("Evdev device detached: %s (%v)", label, err)
			return
		}
		if n == 0 {
			continue
		}
		if (fds[0].Revents & unix.POLLNVAL) != 0 {
			logger.Warnf("Evdev device detached: %s (POLLNVAL)", label)
			return
		}

		for {
			readN, readErr := unix.Read(fd, buf)
			if readErr == unix.EAGAIN || readErr == unix.EWOULDBLOCK {
				if (fds[0].Revents & (unix.POLLERR | unix.POLLHUP)) != 0 {
					logger.Warnf("Evdev device detached: %s", label)
					return
				}
				break
			}
			if readErr != nil || readN < len(buf) {
				if readErr != nil {
					logger.Warnf("Evdev device detached: %s (%v)", label, readErr)
				} else {
					logger.Warnf("Evdev device detached: %s (EOF)", label)
				}
				return
			}
			ev.Type = binary.LittleEndian.Uint16(buf[16:18])
			ev.Code = binary.LittleEndian.Uint16(buf[18:20])
			ev.Value = int32(binary.LittleEndian.Uint32(buf[20:24]))

			l.processInputEvent(devIdx, ev.Type, ev.Code, ev.Value)
		}
	}
}

func (l *EvdevListener) processInputEvent(devIdx int, evType, evCode uint16, value int32) {
	if evType != evKey || value == 2 {
		return
	}

	_, isMod := trackedModifiers[evCode]
	if isMod || evCode == l.targetCode {
		l.mu.Lock()
		if value == 1 {
			m := l.heldByDev[devIdx]
			if m == nil {
				m = make(map[uint16]bool)
				l.heldByDev[devIdx] = m
			}
			m[evCode] = true
		} else if value == 0 {
			if m := l.heldByDev[devIdx]; m != nil && m[evCode] {
				delete(m, evCode)
				if len(m) == 0 {
					delete(l.heldByDev, devIdx)
				}
				l.notifyReleaseLocked()
			}
		}
		l.mu.Unlock()
	}

	if evCode != l.targetCode {
		return
	}
	l.handleKeyEvent(value)
}

func (l *EvdevListener) handleKeyEvent(value int32) {
	if value == 2 { // key repeat
		return
	}
	l.mu.Lock()
	if !l.enabled {
		l.mu.Unlock()
		return
	}

	if l.cfg.Mode == "toggle" {
		if value == 1 {
			if !l.isActive {
				l.isActive = true
				l.toggleStopping = false
				l.mu.Unlock()
				l.dispatchAction(true)
				return
			}
			l.toggleStopping = true
			l.mu.Unlock()
			return
		}
		if value == 0 && l.isActive && l.toggleStopping {
			l.isActive = false
			l.toggleStopping = false
			l.mu.Unlock()
			l.dispatchAction(false)
			return
		}
		l.mu.Unlock()
		return
	}

	// push_to_talk
	if value == 1 && !l.isActive {
		l.isActive = true
		l.mu.Unlock()
		l.dispatchAction(true)
		return
	}
	if value == 0 && l.isActive {
		l.isActive = false
		l.mu.Unlock()
		l.dispatchAction(false)
		return
	}
	l.mu.Unlock()
}
