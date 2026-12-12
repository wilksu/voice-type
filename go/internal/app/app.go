package app

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"voice-type/internal/asr"
	"voice-type/internal/audio"
	"voice-type/internal/config"
	"voice-type/internal/hotkey"
	"voice-type/internal/injector"
	"voice-type/internal/kwin"
	"voice-type/internal/logger"
	"voice-type/internal/notify"
	"voice-type/internal/polish"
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

type SpeechStats struct {
	TotalRMS     float64
	PeakFrameRMS float64
	ActiveFrames int
}

// AnalyzeSpeech checks whether samples contain active speech frames above typical
// background fan/mic hum while allowing brief quiet utterances inside longer holds.
func AnalyzeSpeech(samples []float32, sampleRate int) (bool, SpeechStats) {
	totalRMS := ComputeRMS(samples)
	stats := SpeechStats{TotalRMS: totalRMS}
	if len(samples) == 0 || totalRMS < 0.002 {
		return false, stats
	}

	frameSize := sampleRate / 20 // 50ms
	if frameSize <= 0 || len(samples) < frameSize {
		stats.PeakFrameRMS = totalRMS
		if totalRMS >= 0.009 {
			stats.ActiveFrames = 1
			return true, stats
		}
		return false, stats
	}

	for i := 0; i+frameSize <= len(samples); i += frameSize {
		frameRMS := ComputeRMS(samples[i : i+frameSize])
		if frameRMS > stats.PeakFrameRMS {
			stats.PeakFrameRMS = frameRMS
		}
		if frameRMS >= 0.009 {
			stats.ActiveFrames++
		}
	}
	return stats.ActiveFrames >= 2, stats
}

// HasSpeech returns true only when audio has enough active speech frames above
// typical mic noise/fan hum, preventing "嗯/可以" hallucinations on silence.
func HasSpeech(samples []float32, sampleRate int) bool {
	ok, _ := AnalyzeSpeech(samples, sampleRate)
	return ok
}

// FindPauseSplit looks for a natural >=350ms quiet pause after at least 2.0s of audio,
// returning a sample index inside the pause where the segment can be cleanly finalized.
func FindPauseSplit(samples []float32, sampleRate int) int {
	frameSize := sampleRate / 20 // 50ms frame (800 samples at 16kHz)
	minSegmentSamples := sampleRate * 2
	const pauseFramesNeeded = 7 // 350ms quiet pause
	const silenceRMS = 0.008

	if len(samples) < minSegmentSamples+pauseFramesNeeded*frameSize {
		return 0
	}

	quietRun := 0
	// Scan from 1.5s onward so we don't split tiny leading silence
	startFrame := (sampleRate * 3 / 2) / frameSize
	totalFrames := len(samples) / frameSize
	for f := startFrame; f < totalFrames; f++ {
		frame := samples[f*frameSize : (f+1)*frameSize]
		if ComputeRMS(frame) < silenceRMS {
			quietRun++
			if quietRun == pauseFramesNeeded {
				// Split in the middle of the quiet pause
				splitFrame := f - pauseFramesNeeded/2
				return splitFrame * frameSize
			}
		} else {
			quietRun = 0
		}
	}
	return 0
}

type VoiceTypeApp struct {
	cfgPath    string
	cfg        config.AppConfig
	recorder   *audio.PipeWireRecorder
	asr        asr.Recognizer
	previewAsr asr.Recognizer
	polisher   *polish.DoubaoPolisher
	injector   *injector.WaylandTextInjector
	notifier   *notify.StatusNotifier

	mu               sync.Mutex
	processMu        sync.Mutex
	listener         *hotkey.EvdevListener
	tray             *tray.Tray
	enabled          atomic.Bool
	polishEnabled    atomic.Bool
	quitting         atomic.Bool
	recycling        atomic.Bool
	recording        bool
	reloadCh         chan struct{}
	sessionID        atomic.Int64
	previewStop      chan struct{}
	previewDone      chan struct{}
	targetCaptureCh  <-chan kwin.WindowTarget
	committedParts   []string
	committedSamples int
}

func initPreviewRecognizer(cfg config.AppConfig, mainAsr asr.Recognizer) asr.Recognizer {
	pe := strings.ToLower(strings.TrimSpace(cfg.Asr.PreviewEngine))
	if pe == "" || pe == "off" || !config.LookupEngine(pe).SupportsLivePreview {
		return nil
	}
	if pe == strings.ToLower(strings.TrimSpace(cfg.Asr.Engine)) &&
		cfg.Asr.PreviewConfig().ResolvedModelDir() == cfg.Asr.ResolvedModelDir() {
		return mainAsr
	}
	return asr.NewRecognizer(cfg.Asr.PreviewConfig(), cfg.Polish.Glossary)
}

func New(cfgPath string, cfg config.AppConfig) *VoiceTypeApp {
	logger.SetLevel(cfg.Logging.Level)
	mainAsr := asr.NewRecognizer(cfg.Asr, cfg.Polish.Glossary)
	app := &VoiceTypeApp{
		cfgPath:    cfgPath,
		cfg:        cfg,
		recorder:   audio.NewPipeWireRecorder(audio.SampleRate),
		asr:        mainAsr,
		previewAsr: initPreviewRecognizer(cfg, mainAsr),
		polisher:   polish.NewDoubaoPolisher(cfg.Polish),
		injector:   injector.NewWaylandTextInjector(cfg.Injector),
		notifier:   notify.NewStatusNotifier(cfg.Notify),
		reloadCh:   make(chan struct{}, 1),
	}
	app.enabled.Store(true)
	app.polishEnabled.Store(cfg.Polish.Enabled)
	return app
}

func (a *VoiceTypeApp) onStart() {
	a.mu.Lock()
	sid := a.sessionID.Add(1)
	hk := a.cfg.Hotkey
	a.mu.Unlock()

	hasTextInput, textInputKnown := kwin.QueryActiveTextInput()
	if hk.RequireTextInput && textInputKnown && !hasTextInput {
		logger.Infof("[sid=%d] Ignored hotkey: no text-input focus (kwin_text_input=false)", sid)
		return
	}

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	captureCh := make(chan kwin.WindowTarget, 1)

	a.mu.Lock()
	a.previewStop = stopCh
	a.previewDone = doneCh
	a.targetCaptureCh = captureCh
	a.committedParts = nil
	a.committedSamples = 0
	notifier := a.notifier
	prevAsr := a.previewAsr
	a.mu.Unlock()

	go func() {
		captureCh <- kwin.CaptureActiveWindow()
	}()

	err := a.recorder.Start()
	if err != nil {
		close(doneCh)
		a.mu.Lock()
		if a.previewDone == doneCh {
			a.previewDone = nil
			a.previewStop = nil
			a.targetCaptureCh = nil
		}
		a.mu.Unlock()
		logger.Errorf("[sid=%d] Failed to start recording: %v", sid, err)
		notifier.OnError("录音失败", err.Error())
		return
	}

	a.mu.Lock()
	a.recording = true
	a.mu.Unlock()

	notifier.OnListeningStart()
	textInputDiag := "n/a"
	if textInputKnown {
		textInputDiag = fmt.Sprintf("%t", hasTextInput)
	}
	logger.Infof("[sid=%d] Recording started (hotkey=%s mode=%s kwin_text_input=%s)", sid, hk.Key, hk.Mode, textInputDiag)
	if prevAsr != nil {
		go a.previewLoop(sid, stopCh, doneCh, prevAsr)
	} else {
		close(doneCh)
	}
}

func (a *VoiceTypeApp) previewLoop(sid int64, stopCh <-chan struct{}, doneCh chan struct{}, prevAsr asr.Recognizer) {
	defer close(doneCh)

	lastShown := ""
	select {
	case <-stopCh:
		return
	case <-time.After(450 * time.Millisecond):
	}

	ticker := time.NewTicker(450 * time.Millisecond)
	defer ticker.Stop()

	for {
		if sid != a.sessionID.Load() {
			return
		}

		a.mu.Lock()
		offset := a.committedSamples
		a.mu.Unlock()

		seg, _ := a.recorder.SnapshotFrom(offset)
		if len(seg) >= audio.SampleRate/3 {
			// If a natural pause occurred after >=2s, finalize that segment once and advance offset
			if split := FindPauseSplit(seg, audio.SampleRate); split > 0 {
				if ComputeRMS(seg[:split]) >= 0.004 {
					if part, err := prevAsr.Transcribe(seg[:split], audio.SampleRate); err == nil && part != "" {
						a.mu.Lock()
						if sid == a.sessionID.Load() {
							a.committedParts = append(a.committedParts, part)
							a.committedSamples += split
						}
						a.mu.Unlock()
						seg = seg[split:]
					}
				} else {
					a.mu.Lock()
					if sid == a.sessionID.Load() {
						a.committedSamples += split
					}
					a.mu.Unlock()
					seg = seg[split:]
				}
			}

			// Preview only the active (uncommitted) segment, capped at last 8s
			previewSamples := seg
			maxPreview := audio.SampleRate * 8
			if len(previewSamples) > maxPreview {
				previewSamples = previewSamples[len(previewSamples)-maxPreview:]
			}

			var tailText string
			if len(previewSamples) >= audio.SampleRate/3 && ComputeRMS(previewSamples) >= 0.004 {
				if t, err := prevAsr.Transcribe(previewSamples, audio.SampleRate); err == nil {
					tailText = t
				}
			}

			a.mu.Lock()
			combined := strings.Join(a.committedParts, "") + tailText
			notifier := a.notifier
			a.mu.Unlock()

			if combined != "" && sid == a.sessionID.Load() {
				select {
				case <-stopCh:
					return
				default:
				}
				formatted := FormatPreviewText(combined, 24)
				if formatted != lastShown {
					lastShown = formatted
					notifier.OnListeningPreview(formatted)
				}
			}
		}

		select {
		case <-stopCh:
			return
		case <-ticker.C:
		}
	}
}

func (a *VoiceTypeApp) onStop() {
	a.mu.Lock()
	sid := a.sessionID.Load()
	wasRecording := a.recording
	a.recording = false
	if a.previewStop != nil {
		close(a.previewStop)
		a.previewStop = nil
	}
	previewDone := a.previewDone
	a.previewDone = nil
	captureCh := a.targetCaptureCh
	a.targetCaptureCh = nil
	minDur := a.cfg.Hotkey.MinDurationSec
	notifier := a.notifier
	a.mu.Unlock()

	if !wasRecording {
		return
	}

	rec := a.recorder.Stop()
	if rec == nil {
		logger.Infof("[sid=%d] Dropped: no audio recorded (min=%.2fs)", sid, minDur)
		notifier.OnDone("")
		return
	}
	logger.Infof("[sid=%d] Recording stopped (audio=%.2fs wall=%.2fs samples=%d)", sid, rec.DurationSec, rec.ElapsedSec, len(rec.Samples))
	if rec.DurationSec < minDur {
		logger.Infof("[sid=%d] Dropped: recording too short (audio=%.2fs < min=%.2fs wall=%.2fs)", sid, rec.DurationSec, minDur, rec.ElapsedSec)
		notifier.OnDone("")
		return
	}

	go a.processAudio(sid, rec.Samples, rec.SampleRate, rec.DurationSec, previewDone, captureCh)
}

func (a *VoiceTypeApp) processAudio(sid int64, samples []float32, sampleRate int, durationSec float64, previewDone <-chan struct{}, captureCh <-chan kwin.WindowTarget) {
	t0 := time.Now()
	a.processMu.Lock()
	defer a.processMu.Unlock()
	queueWaitMs := time.Since(t0).Milliseconds()
	if queueWaitMs > 5 {
		logger.Infof("[sid=%d] Waited %dms for previous pipeline job", sid, queueWaitMs)
	}

	// Wait briefly for preview goroutine to unwind so preview and final ASR don't contend for CPU threads.
	if previewDone != nil {
		select {
		case <-previewDone:
		case <-time.After(300 * time.Millisecond):
		}
	}

	a.mu.Lock()
	notifier := a.notifier
	asrRec := a.asr
	polisher := a.polisher
	inj := a.injector
	listener := a.listener
	engineName := a.cfg.Asr.Engine
	logTranscript := a.cfg.Logging.LogTranscript
	restoreFocus := a.cfg.Injector.RestoreFocus
	a.mu.Unlock()

	ok, speechStats := AnalyzeSpeech(samples, sampleRate)
	if !ok {
		logger.Infof("[sid=%d] Dropped: no active speech (audio=%.2fs rms=%.4f peak_frame=%.4f active_frames=%d)",
			sid, durationSec, speechStats.TotalRMS, speechStats.PeakFrameRMS, speechStats.ActiveFrames)
		notifier.OnDone("")
		return
	}

	notifier.OnProcessing()

	tAsr := time.Now()
	rawText, err := asrRec.Transcribe(samples, sampleRate)
	asrMs := time.Since(tAsr).Milliseconds()
	if err != nil {
		logger.Errorf("[sid=%d] ASR failed (%dms, engine=%s): %v", sid, asrMs, engineName, err)
		notifier.OnError("识别失败", err.Error())
		return
	}
	rawText = strings.TrimSpace(rawText)

	if rawText == "" {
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
	}

	notifier.OnInjecting()

	var target kwin.WindowTarget
	if captureCh != nil {
		select {
		case target = <-captureCh:
		case <-time.After(150 * time.Millisecond):
		}
	}

	focusStatus := "disabled"
	focusApp := target.ResourceClass
	if restoreFocus {
		if target.WindowID != "" {
			var curCls string
			focusStatus, curCls = kwin.RestoreActiveWindow(target.WindowID)
			if curCls != "" {
				focusApp = curCls
			}
			if focusStatus == "restored" {
				// Allow KWin a brief moment to deliver wl_keyboard.enter to the restored window
				time.Sleep(80 * time.Millisecond)
			}
		} else {
			focusStatus = "no_target"
		}
	}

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

	targetInfo := fmt.Sprintf("%s focus=%s app=%s", kwin.QueryFocusDiagnostic(), focusStatus, focusApp)
	injStats, err := inj.InjectWithStats(finalText)
	if err != nil {
		logger.Errorf("[sid=%d] Inject failed (asr=%dms polish=%dms[%s] %s): %v",
			sid, asrMs, polishMs, polishStatus, targetInfo, err)
		notifier.OnError("上屏失败", err.Error())
		return
	}

	totalMs := time.Since(t0).Milliseconds()
	if logTranscript {
		logger.Debugf("[sid=%d] Done total=%dms (asr=%dms polish=%dms[%s] mod_wait=%dms inject=%dms[backup=%dms(%s) wl_copy=%dms paste_delay=%dms ydotool=%dms restore_delay=%dms]) %s %q -> %q",
			sid, totalMs, asrMs, polishMs, polishStatus, modWaitMs,
			injStats.TotalMs, injStats.ReadClipMs, injStats.BackupStatus, injStats.WriteClipMs,
			injStats.PasteDelayMs, injStats.YdotoolMs, injStats.RestoreDelayMs, targetInfo, rawText, finalText)
	} else {
		logger.Infof("[sid=%d] Done total=%dms (asr=%dms polish=%dms[%s] mod_wait=%dms inject=%dms[backup=%dms(%s) wl_copy=%dms paste_delay=%dms ydotool=%dms restore_delay=%dms]) %s len=%d->%d",
			sid, totalMs, asrMs, polishMs, polishStatus, modWaitMs,
			injStats.TotalMs, injStats.ReadClipMs, injStats.BackupStatus, injStats.WriteClipMs,
			injStats.PasteDelayMs, injStats.YdotoolMs, injStats.RestoreDelayMs, targetInfo,
			len([]rune(rawText)), len([]rune(finalText)))
	}
	notifier.OnDone(FormatPreviewText(finalText, 36))
	a.maybeRecycleASR()
}

func currentRSSMB() int {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages <= 0 {
		return 0
	}
	return int((pages * int64(os.Getpagesize())) / (1024 * 1024))
}

func (a *VoiceTypeApp) maybeRecycleASR() {
	a.mu.Lock()
	maxMB := a.cfg.Asr.MaxRSSMB
	a.mu.Unlock()
	if maxMB <= 0 {
		return
	}
	beforeMB := currentRSSMB()
	if beforeMB <= maxMB {
		return
	}
	if !a.recycling.CompareAndSwap(false, true) {
		return
	}
	defer a.recycling.Store(false)

	a.mu.Lock()
	if a.recording || a.quitting.Load() || a.asr == nil {
		a.mu.Unlock()
		return
	}
	cfg := a.cfg
	oldAsr := a.asr
	oldPreview := a.previewAsr
	newAsr := asr.NewRecognizer(cfg.Asr, cfg.Polish.Glossary)
	newPreview := initPreviewRecognizer(cfg, newAsr)
	a.asr = newAsr
	a.previewAsr = newPreview
	a.mu.Unlock()

	oldAsr.Close()
	if oldPreview != nil && oldPreview != oldAsr {
		oldPreview.Close()
	}
	asr.TrimMemory()

	if err := newAsr.Load(); err != nil {
		logger.Errorf("Recycle ASR reload failed: %v", err)
	}
	if newPreview != nil && newPreview != newAsr {
		if err := newPreview.Load(); err != nil {
			logger.Warnf("Recycle preview ASR reload failed: %v", err)
		}
	}
	logger.Infof("Recycled ASR recognizer (RSS %d MB > %d MB limit) -> now %d MB", beforeMB, maxMB, currentRSSMB())
}

func (a *VoiceTypeApp) closeRecognizers() {
	a.mu.Lock()
	mainRec := a.asr
	prevRec := a.previewAsr
	a.asr = nil
	a.previewAsr = nil
	a.mu.Unlock()
	if mainRec != nil {
		mainRec.Close()
	}
	if prevRec != nil && prevRec != mainRec {
		prevRec.Close()
	}
}

func (a *VoiceTypeApp) Run() error {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	logger.Infof("Starting voice-type (engine=%s preview=%s hotkey=%s/%s min_dur=%.2fs paste=%s paste_delay=%dms restore=%t restore_delay=%dms notify=%s polish=%t log_level=%s log_transcript=%t)",
		cfg.Asr.Engine, cfg.Asr.PreviewEngine, cfg.Hotkey.Key, cfg.Hotkey.Mode, cfg.Hotkey.MinDurationSec,
		cfg.Injector.PasteShortcut, cfg.Injector.PasteDelayMs, cfg.Injector.RestoreClipboard, cfg.Injector.RestoreDelayMs,
		cfg.Notify.Mode, cfg.Polish.Enabled, cfg.Logging.Level, cfg.Logging.LogTranscript)

	if missing := a.injector.CheckDependencies(); len(missing) > 0 {
		return fmt.Errorf("missing system tools: %s", strings.Join(missing, ", "))
	}
	if err := a.injector.EnsureYdotoold(); err != nil {
		return err
	}
	defer a.injector.Cleanup()

	if err := a.asr.Load(); err != nil {
		return err
	}
	defer a.closeRecognizers()

	if a.previewAsr != nil && a.previewAsr != a.asr {
		if err := a.previewAsr.Load(); err != nil {
			logger.Warnf("Preview ASR load failed (disabling preview): %v", err)
			a.mu.Lock()
			a.previewAsr = nil
			a.mu.Unlock()
		}
	}

	if a.polishEnabled.Load() {
		a.polisher.ResolveModel()
	}

	tr, err := tray.Start(true, a.polishEnabled.Load(), a.cfg.Hotkey.Key, tray.Callbacks{
		OnToggleEnabled: func(enabled bool) {
			a.enabled.Store(enabled)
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
	a.notifier.OnReady(a.cfg.Hotkey.Key)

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
	a.mu.Lock()
	oldKey := a.cfg.Hotkey.Key
	oldEngine := a.cfg.Asr.Engine
	oldLang := a.cfg.Asr.Language
	oldModelDir := a.cfg.Asr.ModelDir
	oldPreviewEngine := a.cfg.Asr.PreviewEngine
	oldPreviewModelDir := a.cfg.Asr.PreviewModelDir
	a.cfg = cfg
	oldNotifier := a.notifier
	a.notifier = notify.NewStatusNotifier(cfg.Notify)
	a.polisher = polish.NewDoubaoPolisher(cfg.Polish)
	a.injector.UpdateConfig(cfg.Injector)
	var oldAsr asr.Recognizer
	if cfg.Asr.Engine != oldEngine || cfg.Asr.Language != oldLang || cfg.Asr.ModelDir != oldModelDir || cfg.Polish.Glossary != "" {
		if cfg.Asr.Engine != oldEngine || cfg.Asr.Language != oldLang || cfg.Asr.ModelDir != oldModelDir || cfg.Asr.Engine == "whisper" {
			oldAsr = a.asr
			a.asr = asr.NewRecognizer(cfg.Asr, cfg.Polish.Glossary)
		}
	}
	newAsr := a.asr
	var oldPreviewAsr asr.Recognizer
	if cfg.Asr.PreviewEngine != oldPreviewEngine || cfg.Asr.PreviewModelDir != oldPreviewModelDir || cfg.Asr.Language != oldLang || oldAsr != nil {
		if a.previewAsr != nil && a.previewAsr != oldAsr && a.previewAsr != newAsr {
			oldPreviewAsr = a.previewAsr
		}
		a.previewAsr = initPreviewRecognizer(cfg, newAsr)
	}
	newPreviewAsr := a.previewAsr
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

	oldNotifier.Close()
	if oldAsr != nil {
		oldAsr.Close()
		go func() { _ = newAsr.Load() }()
	}
	if oldPreviewAsr != nil {
		oldPreviewAsr.Close()
	}
	if newPreviewAsr != nil && newPreviewAsr != newAsr {
		go func() {
			if err := newPreviewAsr.Load(); err != nil {
				logger.Warnf("Reload preview ASR failed: %v", err)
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
	logger.Infof("Reloaded config from %s", a.cfgPath)
}

func OpenSettingsWindow(cfgPath string) {
	settingsweb.Open(cfgPath, nil)
}

func (a *VoiceTypeApp) Stop() {
	a.quitting.Store(true)
	a.mu.Lock()
	if a.previewStop != nil {
		close(a.previewStop)
		a.previewStop = nil
	}
	if a.listener != nil {
		a.listener.Stop()
	}
	a.mu.Unlock()
}
