package app

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"voice-type/internal/asr"
	"voice-type/internal/audio"
	"voice-type/internal/config"
	"voice-type/internal/hotkey"
	"voice-type/internal/hotwords"
	"voice-type/internal/injector"
	"voice-type/internal/logger"
	"voice-type/internal/notify"
	"voice-type/internal/polish"
	"voice-type/internal/service"
	"voice-type/internal/settingsweb"
	"voice-type/internal/tray"
)

func FormatPreviewText(text string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(text), " ")
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	return "…" + string(runes[len(runes)-(maxRunes-1):])
}

func ComputeRMS(samples []float32) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	return math.Sqrt(sum / float64(len(samples)))
}

// AdaptiveMeter normalizes raw PCM RMS into [0.0, 1.0] for the HUD waveform
// by continuously adapting to the active microphone's noise floor and speech
// envelope, so far-field or low-gain microphones animate as crisply as loud ones.
type AdaptiveMeter struct {
	mu         sync.Mutex
	noiseFloor float64
	peakRef    float64
	hasFloor   bool
}

func NewAdaptiveMeter() *AdaptiveMeter {
	return &AdaptiveMeter{
		noiseFloor: 0.0008,
		peakRef:    0.015,
	}
}

func (m *AdaptiveMeter) Level(rms float32) float64 {
	r := float64(rms)
	if r <= 0.0003 {
		return 0
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.hasFloor {
		m.noiseFloor = math.Min(r, 0.004)
		m.hasFloor = true
	} else if r < m.noiseFloor {
		m.noiseFloor = m.noiseFloor*0.75 + r*0.25
	} else if r < m.noiseFloor*1.6 {
		m.noiseFloor = m.noiseFloor*0.985 + r*0.015
	}
	if m.noiseFloor < 0.0003 {
		m.noiseFloor = 0.0003
	} else if m.noiseFloor > 0.008 {
		m.noiseFloor = 0.008
	}

	gate := math.Max(0.0006, m.noiseFloor*1.45)
	if r <= gate {
		m.peakRef = math.Max(gate*3.0, m.peakRef*0.992)
		return 0
	}

	if r > m.peakRef {
		m.peakRef = m.peakRef*0.45 + r*0.55
	} else {
		m.peakRef = math.Max(gate*3.0, m.peakRef*0.985)
	}
	if m.peakRef < 0.004 {
		m.peakRef = 0.004
	} else if m.peakRef > 0.35 {
		m.peakRef = 0.35
	}

	floorDB := 20.0 * math.Log10(gate)
	ceilDB := math.Max(floorDB+14.0, 20.0*math.Log10(m.peakRef))
	norm := (20.0*math.Log10(r) - floorDB) / (ceilDB - floorDB)
	if norm < 0 {
		return 0
	}
	if norm > 1 {
		return 1
	}
	return norm
}

// NormalizePeak applies linear gain (capped at 12.0x) when peak speech amplitude
// falls in the quiet range [0.004, 0.55), targeting 0.75 without amplifying digital silence.
func NormalizePeak(samples []float32) []float32 {
	if len(samples) == 0 {
		return samples
	}
	var peak float64
	for _, s := range samples {
		a := math.Abs(float64(s))
		if a > peak {
			peak = a
		}
	}
	if peak < 0.004 || peak >= 0.55 {
		return samples
	}
	gain := 0.75 / peak
	if gain > 12.0 {
		gain = 12.0
	}
	out := make([]float32, len(samples))
	for i, s := range samples {
		v := float64(s) * gain
		if v > 1.0 {
			v = 1.0
		} else if v < -1.0 {
			v = -1.0
		}
		out[i] = float32(v)
	}
	return out
}

type SpeechStats struct {
	TotalRMS     float64
	PeakFrameRMS float64
	NoiseFloor   float64
	ActiveFrames int
}

// AnalyzeSpeech checks whether samples contain active speech above the recording's
// own noise floor (adaptive SNR) or absolute speech energy, rejecting digital silence
// and flat steady background hum while accepting quiet/low-gain microphones.
func AnalyzeSpeech(samples []float32, sampleRate int) (bool, SpeechStats) {
	totalRMS := ComputeRMS(samples)
	stats := SpeechStats{TotalRMS: totalRMS}
	if len(samples) == 0 {
		return false, stats
	}

	frameSize := sampleRate / 20 // 50ms
	if frameSize <= 0 || len(samples) < frameSize {
		stats.PeakFrameRMS = totalRMS
		stats.NoiseFloor = totalRMS
		if totalRMS >= 0.004 {
			stats.ActiveFrames = 1
			return true, stats
		}
		return false, stats
	}

	numFrames := len(samples) / frameSize
	frames := make([]float64, 0, numFrames)
	for i := 0; i+frameSize <= len(samples); i += frameSize {
		frameRMS := ComputeRMS(samples[i : i+frameSize])
		frames = append(frames, frameRMS)
		if frameRMS > stats.PeakFrameRMS {
			stats.PeakFrameRMS = frameRMS
		}
	}
	if stats.PeakFrameRMS < 0.0005 {
		return false, stats
	}

	sorted := make([]float64, len(frames))
	copy(sorted, frames)
	sort.Float64s(sorted)
	noiseFloor := sorted[len(sorted)/5] // 20th percentile
	stats.NoiseFloor = noiseFloor

	adaptiveThresh := math.Max(0.0022, noiseFloor*2.2)
	absFrames := 0
	for _, f := range frames {
		if f >= adaptiveThresh {
			stats.ActiveFrames++
		}
		if f >= 0.009 {
			absFrames++
		}
	}

	if absFrames >= 2 || stats.PeakFrameRMS >= 0.015 {
		return true, stats
	}
	return stats.PeakFrameRMS >= 0.0028 && stats.ActiveFrames >= 2, stats
}

// HasSpeech returns true only when audio has enough active speech frames above
// typical mic noise/fan hum, preventing hallucinations on silence.
func HasSpeech(samples []float32, sampleRate int) bool {
	ok, _ := AnalyzeSpeech(samples, sampleRate)
	return ok
}

type VoiceTypeApp struct {
	cfgPath  string
	cfg      config.AppConfig
	recorder *audio.PipeWireRecorder
	asr      asr.Recognizer
	hotwords *hotwords.Store
	polisher *polish.DoubaoPolisher
	injector *injector.WaylandTextInjector
	notifier *notify.StatusNotifier
	meter    *AdaptiveMeter

	mu            sync.Mutex
	processMu     sync.Mutex
	listener      *hotkey.EvdevListener
	tray          *tray.Tray
	enabled       atomic.Bool
	polishEnabled atomic.Bool
	quitting      atomic.Bool
	recording     bool
	reloadCh      chan struct{}
	sessionID     atomic.Int64
	maxDurTimer   *time.Timer
	idleTimer     *time.Timer
	meterStop     chan struct{}
	pipelineWG    sync.WaitGroup
}

func New(cfgPath string, cfg config.AppConfig) *VoiceTypeApp {
	logger.SetLevel(cfg.Logging.Level)
	rec := audio.NewPipeWireRecorder(audio.SampleRate)
	rec.SetPreRollMs(cfg.Hotkey.PreRollMs)

	hwStore := hotwords.NewStore(cfg.Asr.ResolvedHotwordsFile())
	asrRec := asr.NewRecognizer(cfg.Asr)
	polisher := polish.NewDoubaoPolisher(cfg.Polish)

	app := &VoiceTypeApp{
		cfgPath:  cfgPath,
		cfg:      cfg,
		recorder: rec,
		asr:      asrRec,
		hotwords: hwStore,
		polisher: polisher,
		injector: injector.NewWaylandTextInjector(cfg.Injector),
		notifier: notify.NewStatusNotifier(cfg.Notify),
		meter:    NewAdaptiveMeter(),
		reloadCh: make(chan struct{}, 1),
	}
	app.wireASRHotwords(asrRec)
	app.wirePolisherHotwords(polisher)
	app.enabled.Store(true)
	app.polishEnabled.Store(cfg.Polish.Enabled)
	return app
}

func (a *VoiceTypeApp) wireASRHotwords(rec asr.Recognizer) {
	if rec == nil {
		return
	}
	rec.SetHotwordsProvider(func() string {
		a.mu.Lock()
		store := a.hotwords
		a.mu.Unlock()
		if store == nil {
			return ""
		}
		return store.CSV(hotwords.DefaultMaxHotwords)
	})
}

func (a *VoiceTypeApp) wirePolisherHotwords(pol *polish.DoubaoPolisher) {
	if pol == nil {
		return
	}
	pol.SetHotwordsProvider(func() []string {
		a.mu.Lock()
		store := a.hotwords
		a.mu.Unlock()
		if store == nil {
			return nil
		}
		return store.Words(hotwords.DefaultMaxHotwords)
	})
}

func (a *VoiceTypeApp) cancelIdleUnload() {
	a.mu.Lock()
	if a.idleTimer != nil {
		a.idleTimer.Stop()
		a.idleTimer = nil
	}
	a.mu.Unlock()
}

func (a *VoiceTypeApp) scheduleIdleUnload() {
	a.mu.Lock()
	if a.idleTimer != nil {
		a.idleTimer.Stop()
		a.idleTimer = nil
	}
	idleSec := a.cfg.Asr.IdleUnloadSec
	if idleSec <= 0 || a.recording || a.quitting.Load() {
		a.mu.Unlock()
		return
	}
	a.idleTimer = time.AfterFunc(time.Duration(idleSec)*time.Second, func() {
		a.unloadIdleASR()
	})
	a.mu.Unlock()
}

func (a *VoiceTypeApp) unloadIdleASR() {
	if !a.processMu.TryLock() {
		return
	}
	defer a.processMu.Unlock()

	a.mu.Lock()
	if a.recording || a.quitting.Load() || a.asr == nil {
		a.mu.Unlock()
		return
	}
	rec := a.asr
	idleSec := a.cfg.Asr.IdleUnloadSec
	a.mu.Unlock()

	if idleSec <= 0 {
		return
	}
	if rec.Unload() {
		logger.Infof("Unloaded idle ASR recognizer after %ds inactivity", idleSec)
	}
}

func (a *VoiceTypeApp) onStart() bool {
	if !a.enabled.Load() {
		return false
	}
	a.cancelIdleUnload()

	a.mu.Lock()
	sid := a.sessionID.Add(1)
	hk := a.cfg.Hotkey
	restoreClip := a.cfg.Injector.RestoreClipboard
	notifier := a.notifier
	a.mu.Unlock()

	if restoreClip {
		a.injector.BeginBackup()
	}

	if err := a.recorder.Start(); err != nil {
		a.injector.CancelBackup()
		logger.Errorf("[sid=%d] Failed to start recording: %v", sid, err)
		notifier.OnError("录音失败", err.Error())
		a.scheduleIdleUnload()
		return false
	}

	a.mu.Lock()
	a.recording = true
	a.stopMeterLocked()
	meterStop := make(chan struct{})
	a.meterStop = meterStop
	if a.maxDurTimer != nil {
		a.maxDurTimer.Stop()
		a.maxDurTimer = nil
	}
	if hk.MaxDurationSec > 0 {
		maxDur := time.Duration(hk.MaxDurationSec * float64(time.Second))
		a.maxDurTimer = time.AfterFunc(maxDur, func() {
			a.onMaxDuration(sid)
		})
	}
	a.mu.Unlock()

	notifier.OnListeningStart()
	go a.meterLoop(sid, meterStop, notifier)
	logger.Infof("[sid=%d] Recording started (hotkey=%s mode=%s pre_roll=%dms)", sid, hk.Key, hk.Mode, hk.PreRollMs)
	return true
}

func (a *VoiceTypeApp) abortRecording(reason string) {
	a.mu.Lock()
	if !a.recording {
		a.mu.Unlock()
		return
	}
	sid := a.sessionID.Load()
	a.recording = false
	a.stopMeterLocked()
	if a.maxDurTimer != nil {
		a.maxDurTimer.Stop()
		a.maxDurTimer = nil
	}
	listener := a.listener
	notifier := a.notifier
	a.mu.Unlock()

	if listener != nil {
		listener.ResetActive()
	}
	if a.recorder != nil {
		_ = a.recorder.Stop()
	}
	if a.injector != nil {
		a.injector.CancelBackup()
	}
	if notifier != nil {
		notifier.OnDone("")
	}
	logger.Infof("[sid=%d] Recording aborted (%s)", sid, reason)
}

func (a *VoiceTypeApp) waitPipeline(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		a.pipelineWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		logger.Warnf("Timed out after %v waiting for in-flight ASR/inject job during shutdown", timeout)
	}
}

func (a *VoiceTypeApp) stopMeterLocked() {
	if a.meterStop != nil {
		close(a.meterStop)
		a.meterStop = nil
	}
}

func (a *VoiceTypeApp) meterLoop(sid int64, stopCh <-chan struct{}, notifier *notify.StatusNotifier) {
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
		}
		if sid != a.sessionID.Load() || a.quitting.Load() {
			return
		}
		rms, hasSamples := a.recorder.ConsumeLevel()
		level := 0.0
		if hasSamples {
			level = a.meter.Level(rms)
		}
		notifier.OnListeningLevel(level)
	}
}

func (a *VoiceTypeApp) onMaxDuration(sid int64) {
	a.mu.Lock()
	if !a.recording || a.sessionID.Load() != sid {
		a.mu.Unlock()
		return
	}
	listener := a.listener
	maxSec := a.cfg.Hotkey.MaxDurationSec
	a.mu.Unlock()

	logger.Warnf("[sid=%d] Max recording duration (%.0fs) reached; stopping", sid, maxSec)
	if listener != nil {
		listener.ResetActive()
	}
	a.onStop()
}

func (a *VoiceTypeApp) onStop() {
	a.mu.Lock()
	sid := a.sessionID.Load()
	wasRecording := a.recording
	a.recording = false
	a.stopMeterLocked()
	if a.maxDurTimer != nil {
		a.maxDurTimer.Stop()
		a.maxDurTimer = nil
	}
	minDur := a.cfg.Hotkey.MinDurationSec
	notifier := a.notifier
	a.mu.Unlock()

	if !wasRecording {
		return
	}

	rec := a.recorder.Stop()
	if rec == nil {
		a.injector.CancelBackup()
		logger.Infof("[sid=%d] Dropped: no audio recorded (min=%.2fs)", sid, minDur)
		notifier.OnDone("")
		a.scheduleIdleUnload()
		return
	}
	logger.Infof("[sid=%d] Recording stopped (audio=%.2fs wall=%.2fs samples=%d)", sid, rec.DurationSec, rec.ElapsedSec, len(rec.Samples))
	if rec.DurationSec < minDur {
		a.injector.CancelBackup()
		logger.Infof("[sid=%d] Dropped: recording too short (audio=%.2fs < min=%.2fs wall=%.2fs)", sid, rec.DurationSec, minDur, rec.ElapsedSec)
		notifier.OnDone("")
		a.scheduleIdleUnload()
		return
	}

	a.pipelineWG.Add(1)
	go a.processAudio(sid, rec.Samples, rec.SampleRate, rec.DurationSec)
}

func (a *VoiceTypeApp) processAudio(sid int64, samples []float32, sampleRate int, durationSec float64) {
	defer a.pipelineWG.Done()
	t0 := time.Now()
	a.processMu.Lock()
	defer a.processMu.Unlock()
	defer a.scheduleIdleUnload()

	queueWaitMs := time.Since(t0).Milliseconds()
	if queueWaitMs > 5 {
		logger.Infof("[sid=%d] Waited %dms for previous pipeline job", sid, queueWaitMs)
	}

	a.mu.Lock()
	notifier := a.notifier
	asrRec := a.asr
	polisher := a.polisher
	inj := a.injector
	listener := a.listener
	engineName := a.cfg.Asr.Engine
	logTranscript := a.cfg.Logging.LogTranscript
	stripPeriod := a.cfg.Polish.StripTrailingPeriod
	a.mu.Unlock()

	ok, speechStats := AnalyzeSpeech(samples, sampleRate)
	if !ok {
		inj.CancelBackup()
		logger.Infof("[sid=%d] Dropped: no active speech (audio=%.2fs rms=%.4f peak_frame=%.4f floor=%.4f active_frames=%d)",
			sid, durationSec, speechStats.TotalRMS, speechStats.PeakFrameRMS, speechStats.NoiseFloor, speechStats.ActiveFrames)
		notifier.OnDone("")
		return
	}

	samples = NormalizePeak(samples)
	notifier.OnProcessing()

	tAsr := time.Now()
	rawText, err := asrRec.Transcribe(samples, sampleRate)
	asrMs := time.Since(tAsr).Milliseconds()
	if err != nil {
		inj.CancelBackup()
		logger.Errorf("[sid=%d] ASR failed (%dms, engine=%s): %v", sid, asrMs, engineName, err)
		notifier.OnError("识别失败", err.Error())
		return
	}
	rawText = strings.TrimSpace(rawText)

	if rawText == "" {
		inj.CancelBackup()
		logger.Infof("[sid=%d] Dropped: ASR returned empty text (audio=%.2fs asr=%dms engine=%s)", sid, durationSec, asrMs, engineName)
		notifier.OnDone("")
		return
	}

	finalText := rawText
	var polishMs int64
	polishStatus := "disabled"
	if a.polishEnabled.Load() {
		tPolish := time.Now()
		finalText, polishStatus = polisher.PolishDetailed(rawText)
		polishMs = time.Since(tPolish).Milliseconds()
		if strings.TrimSpace(finalText) == "" {
			finalText = rawText
			polishStatus = "empty_fallback"
		}
	} else if stripPeriod {
		if stripped := polish.StripTrailingPeriod(rawText); stripped != "" {
			finalText = stripped
		}
	}

	notifier.OnInjecting()

	var modWaitMs int64
	if listener != nil {
		tMod := time.Now()
		rem, released := listener.WaitModifiersReleased(400 * time.Millisecond)
		modWaitMs = time.Since(tMod).Milliseconds()
		if !released {
			logger.Warnf("[sid=%d] Modifiers still held before paste after %dms: %v", sid, modWaitMs, rem)
		} else if modWaitMs > 0 {
			logger.Infof("[sid=%d] Waited %dms for modifier release before paste", sid, modWaitMs)
		}
	}

	injStats, err := inj.InjectWithStats(finalText)
	if err != nil {
		logger.Errorf("[sid=%d] Inject failed (asr=%dms polish=%dms[%s]): %v",
			sid, asrMs, polishMs, polishStatus, err)
		notifier.OnError("上屏失败", err.Error())
		return
	}

	totalMs := time.Since(t0).Milliseconds()
	if logTranscript {
		logger.Debugf("[sid=%d] Done total=%dms (asr=%dms polish=%dms[%s] mod_wait=%dms inject=%dms[backup=%dms(%s) wl_copy=%dms paste_delay=%dms ydotool=%dms restore_delay=%dms] rms=%.4f peak=%.4f floor=%.4f) %q -> %q",
			sid, totalMs, asrMs, polishMs, polishStatus, modWaitMs,
			injStats.TotalMs, injStats.ReadClipMs, injStats.BackupStatus, injStats.WriteClipMs,
			injStats.PasteDelayMs, injStats.YdotoolMs, injStats.RestoreDelayMs,
			speechStats.TotalRMS, speechStats.PeakFrameRMS, speechStats.NoiseFloor, rawText, finalText)
	} else {
		logger.Infof("[sid=%d] Done total=%dms (asr=%dms polish=%dms[%s] mod_wait=%dms inject=%dms[backup=%dms(%s) wl_copy=%dms paste_delay=%dms ydotool=%dms restore_delay=%dms] rms=%.4f peak=%.4f floor=%.4f) len=%d->%d",
			sid, totalMs, asrMs, polishMs, polishStatus, modWaitMs,
			injStats.TotalMs, injStats.ReadClipMs, injStats.BackupStatus, injStats.WriteClipMs,
			injStats.PasteDelayMs, injStats.YdotoolMs, injStats.RestoreDelayMs,
			speechStats.TotalRMS, speechStats.PeakFrameRMS, speechStats.NoiseFloor,
			len([]rune(rawText)), len([]rune(finalText)))
	}
	notifier.OnDone(FormatPreviewText(finalText, 36))
}

func (a *VoiceTypeApp) closeRecognizers() {
	a.mu.Lock()
	mainRec := a.asr
	a.asr = nil
	a.mu.Unlock()
	if mainRec != nil {
		mainRec.Close()
	}
}

func (a *VoiceTypeApp) Run() error {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	logger.Infof("Starting voice-type (engine=%s threads=%d http_url=%s proto=%s hotkey=%s/%s pre_roll=%dms min_dur=%.2fs max_dur=%.0fs paste=%s paste_delay=%dms restore=%t restore_delay=%dms notify=%s polish=%t strip_period=%t idle_unload=%ds log_level=%s log_transcript=%t)",
		cfg.Asr.Engine, cfg.Asr.EffectiveNumThreads(), cfg.Asr.HTTPBaseURL, cfg.Asr.HTTPProtocol,
		cfg.Hotkey.Key, cfg.Hotkey.Mode, cfg.Hotkey.PreRollMs, cfg.Hotkey.MinDurationSec, cfg.Hotkey.MaxDurationSec,
		cfg.Injector.PasteShortcut, cfg.Injector.PasteDelayMs, cfg.Injector.RestoreClipboard, cfg.Injector.RestoreDelayMs,
		cfg.Notify.Mode, cfg.Polish.Enabled, cfg.Polish.StripTrailingPeriod,
		cfg.Asr.IdleUnloadSec, cfg.Logging.Level, cfg.Logging.LogTranscript)

	if missing := a.injector.CheckDependencies(); len(missing) > 0 {
		return fmt.Errorf("missing system tools: %s", strings.Join(missing, ", "))
	}
	if err := a.injector.EnsureYdotoold(); err != nil {
		return err
	}
	defer a.injector.Cleanup()

	a.recorder.SetEnabled(true)
	a.recorder.EnsureBackground()
	defer a.recorder.Close()

	if err := a.asr.Load(); err != nil {
		return err
	}
	defer a.closeRecognizers()

	if a.polishEnabled.Load() {
		go a.polisher.ResolveModel()
	}

	tr, err := tray.Start(true, a.polishEnabled.Load(), a.cfg.Hotkey.Key, tray.Callbacks{
		OnToggleEnabled: func(enabled bool) {
			a.enabled.Store(enabled)
			if !enabled {
				a.abortRecording("paused")
			}
			a.recorder.SetEnabled(enabled)
			a.mu.Lock()
			l := a.listener
			a.mu.Unlock()
			if l != nil {
				l.SetEnabled(enabled)
			}
			logger.Infof("Voice input enabled=%v", enabled)
		},
		OnTogglePolish: func(enabled bool) {
			a.polishEnabled.Store(enabled)
			a.mu.Lock()
			a.cfg.Polish.Enabled = enabled
			cfgCopy := a.cfg
			pol := polish.NewDoubaoPolisher(a.cfg.Polish)
			a.wirePolisherHotwords(pol)
			a.polisher = pol
			a.mu.Unlock()
			if err := config.Save(a.cfgPath, cfgCopy); err != nil {
				logger.Warnf("Failed to persist polish toggle to config: %v", err)
			}
			logger.Infof("AI polish enabled=%v", enabled)
		},
		OnOpenSettings: func() {
			settingsweb.Open(a.cfgPath, a.Reload)
		},
		OnQuit: func() {
			a.Stop()
		},
	})
	if err != nil {
		logger.Warnf("System tray disabled: %v", err)
	} else {
		a.tray = tr
		defer tr.Close()
	}

	defer a.notifier.Close()
	defer a.waitPipeline(5 * time.Second)
	a.notifier.OnReady(a.cfg.Hotkey.Key)
	a.scheduleIdleUnload()

	for {
		a.mu.Lock()
		hkCfg := a.cfg.Hotkey
		a.mu.Unlock()

		listener, err := hotkey.NewEvdevListener(hkCfg, a.onStart, a.onStop)
		if err != nil {
			return err
		}
		listener.SetEnabled(a.enabled.Load())

		a.mu.Lock()
		a.listener = listener
		a.mu.Unlock()

		runErr := listener.Run()
		if a.quitting.Load() {
			return nil
		}
		select {
		case <-a.reloadCh:
			continue
		default:
			if runErr != nil {
				return runErr
			}
			return nil
		}
	}
}

func (a *VoiceTypeApp) Reload() {
	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		logger.Errorf("Reload config failed: %v", err)
		return
	}

	a.cancelIdleUnload()
	a.abortRecording("config reload")

	a.mu.Lock()
	oldKey := a.cfg.Hotkey.Key
	oldAsrCfg := a.cfg.Asr
	a.cfg = cfg
	oldNotifier := a.notifier
	a.notifier = notify.NewStatusNotifier(cfg.Notify)
	a.polisher = polish.NewDoubaoPolisher(cfg.Polish)
	a.wirePolisherHotwords(a.polisher)
	a.injector.UpdateConfig(cfg.Injector)
	if a.hotwords != nil {
		a.hotwords.UpdatePath(cfg.Asr.ResolvedHotwordsFile())
	}

	var oldAsr asr.Recognizer
	if cfg.Asr.Engine != oldAsrCfg.Engine ||
		cfg.Asr.ModelDir != oldAsrCfg.ModelDir ||
		cfg.Asr.Language != oldAsrCfg.Language ||
		cfg.Asr.UseITN != oldAsrCfg.UseITN ||
		cfg.Asr.UseInt8 != oldAsrCfg.UseInt8 ||
		cfg.Asr.EffectiveNumThreads() != oldAsrCfg.EffectiveNumThreads() ||
		cfg.Asr.HTTPBaseURL != oldAsrCfg.HTTPBaseURL ||
		cfg.Asr.HTTPProtocol != oldAsrCfg.HTTPProtocol ||
		cfg.Asr.HTTPModel != oldAsrCfg.HTTPModel ||
		cfg.Asr.HTTPAPIKey != oldAsrCfg.HTTPAPIKey ||
		cfg.Asr.HTTPTimeoutSec != oldAsrCfg.HTTPTimeoutSec {
		oldAsr = a.asr
		a.asr = asr.NewRecognizer(cfg.Asr)
		a.wireASRHotwords(a.asr)
	}
	newAsr := a.asr
	oldListener := a.listener
	if oldListener != nil {
		if cfg.Hotkey.Key != oldKey {
			select {
			case a.reloadCh <- struct{}{}:
			default:
			}
			oldListener.Stop()
		} else {
			oldListener.SetMode(cfg.Hotkey.Mode)
		}
	}
	tr := a.tray
	pol := a.polisher
	a.mu.Unlock()

	a.recorder.SetPreRollMs(cfg.Hotkey.PreRollMs)
	oldNotifier.Close()
	if oldAsr != nil {
		oldAsr.Close()
		go func() {
			if err := newAsr.Load(); err != nil {
				logger.Warnf("Reload ASR load failed: %v", err)
			}
		}()
	}
	logger.SetLevel(cfg.Logging.Level)
	a.polishEnabled.Store(cfg.Polish.Enabled)
	if cfg.Polish.Enabled {
		go pol.ResolveModel()
	}
	if tr != nil {
		tr.UpdateState(a.enabled.Load(), cfg.Polish.Enabled, cfg.Hotkey.Key)
	}
	a.scheduleIdleUnload()
	logger.Infof("Reloaded config from %s", a.cfgPath)
}

func OpenSettingsWindow(cfgPath string) {
	settingsweb.OpenAndWait(cfgPath, func() {
		if err := service.ReloadIfActive(); err != nil {
			logger.Warnf("Failed to reload %s after saving settings: %v", service.ServiceName, err)
		}
	})
}

func (a *VoiceTypeApp) Stop() {
	a.quitting.Store(true)
	a.cancelIdleUnload()
	a.abortRecording("shutdown")
	a.mu.Lock()
	a.stopMeterLocked()
	if a.maxDurTimer != nil {
		a.maxDurTimer.Stop()
		a.maxDurTimer = nil
	}
	if a.listener != nil {
		a.listener.Stop()
	}
	a.mu.Unlock()
}
