package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"voice-type/internal/app"
	"voice-type/internal/asr"
	"voice-type/internal/config"
	"voice-type/internal/hotkey"
	"voice-type/internal/injector"
	"voice-type/internal/logger"
	"voice-type/internal/modeldl"
	"voice-type/internal/notify"
	"voice-type/internal/polish"
	"voice-type/internal/service"
)

func main() {
	log.SetFlags(log.Ltime)

	cfgPath := flag.String("config", config.DefaultConfigPath(), "Path to config JSON")
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 {
		printUsage()
		os.Exit(1)
	}

	switch args[0] {
	case "run":
		os.Exit(cmdRun(*cfgPath))
	case "settings":
		app.OpenSettingsWindow(*cfgPath)
	case "doctor":
		os.Exit(cmdDoctor(*cfgPath))
	case "init-config":
		os.Exit(cmdInitConfig(*cfgPath, len(args) > 1 && args[1] == "--force"))
	case "download-model":
		os.Exit(cmdDownloadModel(args[1:]))
	case "service":
		os.Exit(cmdService(args[1:]))
	case "test-polish":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: voice-type test-polish <text>")
			os.Exit(1)
		}
		os.Exit(cmdTestPolish(*cfgPath, strings.Join(args[1:], " ")))
	case "test-asr":
		os.Exit(cmdTestASR(*cfgPath, args[1:]))
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("Usage: voice-type [-config PATH] <command>")
	fmt.Println("Commands:")
	fmt.Println("  run              Start voice-type daemon + tray + HUD")
	fmt.Println("  settings         Open on-demand settings page in browser")
	fmt.Println("  doctor           Check dependencies, devices, models, and LLM")
	fmt.Println("  init-config      Write default config JSON")
	fmt.Println("  download-model   Download ASR model (-engine sensevoice|qwen3-asr)")
	fmt.Println("  service <action> Manage systemd user service (install|uninstall|start|stop|restart|status|logs)")
	fmt.Println("  test-polish      Test LLM polishing and punctuation rules")
	fmt.Println("  test-asr         Test configured ASR engine on a 16kHz mono s16 WAV file")
}

func cmdRun(cfgPath string) int {
	logPath, logErr := logger.InitFileLogging("")
	if logErr == nil {
		defer logger.Close()
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("Load config failed: %v", err)
	}
	if logErr != nil {
		logger.Warnf("Persistent log file unavailable (%v); logging to stderr/journald only", logErr)
	} else {
		logger.Infof("Logging to stderr and %s", logPath)
	}
	application := app.New(cfgPath, cfg)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for sig := range sigCh {
			if sig == syscall.SIGHUP {
				application.Reload()
				continue
			}
			application.Stop()
			go func() {
				time.Sleep(2 * time.Second)
				os.Exit(0)
			}()
			return
		}
	}()

	if err := application.Run(); err != nil {
		log.Printf("Error: %v", err)
		return 1
	}
	return 0
}

func cmdDownloadModel(args []string) int {
	fs := flag.NewFlagSet("download-model", flag.ExitOnError)
	engine := fs.String("engine", "sensevoice", "sensevoice or qwen3-asr")
	source := fs.String("source", "modelscope", "modelscope or hf-mirror")
	force := fs.Bool("force", false, "Re-download even if present")
	_ = fs.Parse(args)

	if err := modeldl.Download(*engine, "", *source, *force); err != nil {
		log.Printf("Download failed: %v", err)
		return 1
	}
	return 0
}

func cmdService(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: voice-type service <install|uninstall|start|stop|restart|status|logs>")
		return 1
	}
	var err error
	switch args[0] {
	case "install":
		err = service.Install()
	case "uninstall":
		err = service.Uninstall()
	default:
		err = service.Control(args[0])
	}
	if err != nil {
		log.Printf("Service command failed: %v", err)
		return 1
	}
	return 0
}

func cmdDoctor(cfgPath string) int {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Printf("Config error: %v", err)
		return 1
	}
	ok := true
	fmt.Println("=== voice-type (Go) environment check ===")
	for _, tool := range []string{"pw-record", "wl-copy", "wl-paste", "ydotool", "ydotoold", "notify-send"} {
		if p, err := exec.LookPath(tool); err == nil {
			fmt.Printf("  tool %-12s: OK (%s)\n", tool, p)
		} else {
			fmt.Printf("  tool %-12s: MISSING\n", tool)
			if tool == "pw-record" || tool == "wl-copy" || tool == "ydotool" {
				ok = false
			}
		}
	}

	sock := injector.SocketPath()
	if injector.IsSocketAlive(sock) {
		fmt.Printf("  ydotoold socket  : OK (%s)\n", sock)
	} else {
		fmt.Printf("  ydotoold socket  : NOT RUNNING (will auto-start on run) (%s)\n", sock)
	}

	code, err := hotkey.ResolveKeycode(cfg.Hotkey.Key)
	if err != nil {
		fmt.Printf("  evdev (%s): ERROR (%v)\n", cfg.Hotkey.Key, err)
		ok = false
	} else {
		devs := hotkey.FindKeyboardDevices(code)
		for _, d := range devs {
			_ = d.Close()
		}
		if len(devs) > 0 {
			fmt.Printf("  evdev (%s): OK (%d readable device(s))\n", cfg.Hotkey.Key, len(devs))
		} else {
			fmt.Printf("  evdev (%s): NO READABLE KEYBOARDS\n", cfg.Hotkey.Key)
			ok = false
		}
	}

	modelDir := cfg.Asr.ResolvedModelDir()
	if err := config.ValidateModelDir(cfg.Asr.Engine, modelDir); err == nil {
		fmt.Printf("  ASR (%-10s)  : OK (%s)\n", cfg.Asr.Engine, modelDir)
	} else {
		fmt.Printf("  ASR (%-10s)  : MISSING (%v)\n", cfg.Asr.Engine, err)
		ok = false
	}

	if cfg.Polish.Enabled {
		pol := polish.NewDoubaoPolisher(cfg.Polish)
		if m := pol.ResolveModel(); m != "" {
			fmt.Printf("  LLM polish server: OK (%s, model=%s)\n", cfg.Polish.BaseURL, m)
		} else {
			fmt.Printf("  LLM polish server: NOT REACHABLE (%s)\n", cfg.Polish.BaseURL)
		}
	} else {
		fmt.Println("  LLM polish server: DISABLED")
	}

	if notify.HasLayerShellHUD() {
		fmt.Println("  HUD backend      : OK (GTK3 + GtkLayerShell)")
	} else {
		fmt.Println("  HUD backend      : UNAVAILABLE (OSD/sound fallback)")
	}
	fmt.Printf("  Log file         : %s\n", logger.LogFilePath())

	if ok {
		return 0
	}
	return 1
}

func cmdInitConfig(cfgPath string, force bool) int {
	p, err := config.SaveDefault(cfgPath, force)
	if err != nil {
		log.Printf("Failed: %v", err)
		return 1
	}
	fmt.Printf("Config written to %s\n", p)
	return 0
}

func cmdTestPolish(cfgPath, text string) int {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Printf("Config error: %v", err)
		return 1
	}
	pol := polish.NewDoubaoPolisher(cfg.Polish)
	fmt.Printf("Raw     : %s\n", text)
	fmt.Printf("Polished: %s\n", pol.Polish(text))
	return 0
}

func parseWAV(raw []byte) ([]float32, int, error) {
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, 0, fmt.Errorf("not a valid RIFF/WAVE file")
	}

	var foundFmt, foundData bool
	var sampleRate int
	var pcm []byte

	offset := 12
	for offset+8 <= len(raw) {
		chunkID := string(raw[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(raw[offset+4 : offset+8]))
		dataStart := offset + 8
		if chunkSize < 0 || dataStart+chunkSize > len(raw) {
			return nil, 0, fmt.Errorf("malformed WAV chunk %q (size=%d)", chunkID, chunkSize)
		}
		chunkData := raw[dataStart : dataStart+chunkSize]

		switch chunkID {
		case "fmt ":
			if len(chunkData) < 16 {
				return nil, 0, fmt.Errorf("WAV fmt chunk too short (%d bytes)", len(chunkData))
			}
			audioFormat := binary.LittleEndian.Uint16(chunkData[0:2])
			channels := binary.LittleEndian.Uint16(chunkData[2:4])
			sampleRate = int(binary.LittleEndian.Uint32(chunkData[4:8]))
			bitsPerSample := binary.LittleEndian.Uint16(chunkData[14:16])
			if audioFormat != 1 || channels != 1 || bitsPerSample != 16 {
				return nil, 0, fmt.Errorf("unsupported WAV format (fmt=%d channels=%d bits=%d; require mono 16-bit PCM)", audioFormat, channels, bitsPerSample)
			}
			foundFmt = true
		case "data":
			pcm = chunkData
			foundData = true
		}

		offset = dataStart + chunkSize
		if chunkSize%2 == 1 {
			offset++
		}
	}

	if !foundFmt || !foundData || sampleRate <= 0 {
		return nil, 0, fmt.Errorf("missing required WAV fmt/data chunk")
	}
	count := len(pcm) / 2
	samples := make([]float32, count)
	for i := 0; i < count; i++ {
		s := int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2]))
		samples[i] = float32(s) / 32768.0
	}
	return samples, sampleRate, nil
}

func cmdTestASR(cfgPath string, args []string) int {
	fs := flag.NewFlagSet("test-asr", flag.ExitOnError)
	lang := fs.String("lang", "", "Override ASR language (auto|zh|en|yue)")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: voice-type test-asr [-lang auto|zh|en] <wav_file>")
		return 1
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Printf("Config error: %v", err)
		return 1
	}
	if *lang != "" {
		cfg.Asr.Language = *lang
	}

	raw, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		log.Printf("Failed to read WAV %s: %v", fs.Arg(0), err)
		return 1
	}
	samples, rate, err := parseWAV(raw)
	if err != nil {
		log.Printf("Invalid WAV %s: %v", fs.Arg(0), err)
		return 1
	}

	rec := asr.NewRecognizer(cfg.Asr)
	defer rec.Close()
	text, err := rec.Transcribe(samples, rate)
	if err != nil {
		log.Printf("ASR error: %v", err)
		return 1
	}
	fmt.Printf("ASR (%s, %.2fs): %s\n", cfg.Asr.Language, float64(len(samples))/float64(rate), text)
	return 0
}
