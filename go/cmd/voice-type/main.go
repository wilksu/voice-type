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

	"voice-type/internal/app"
	"voice-type/internal/asr"
	"voice-type/internal/asrserver"
	"voice-type/internal/config"
	"voice-type/internal/hotkey"
	"voice-type/internal/hotwords"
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
		os.Exit(cmdInitConfig(*cfgPath, args[1:]))
	case "download-model":
		os.Exit(cmdDownloadModel(args[1:]))
	case "service":
		os.Exit(cmdService(args[1:]))
	case "asr-server":
		os.Exit(cmdASRServer(*cfgPath, args[1:]))
	case "hotword", "learn":
		os.Exit(cmdHotword(*cfgPath, args[1:]))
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
	fmt.Println("  init-config      Write default config JSON (-engine sensevoice|qwen3-asr|http-asr, -force)")
	fmt.Println("  download-model   Download ASR model (-engine sensevoice|qwen3-asr)")
	fmt.Println("  service <action> Manage systemd user service (install|uninstall|start|stop|restart|status|logs)")
	fmt.Println("  asr-server <act> Manage optional GPU GGUF llama-server container (check|start|stop|restart|status|logs|install|uninstall)")
	fmt.Println("  hotword <action> Manage dynamic hotwords (list|add <words...>|remove <word>; alias: learn)")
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
	defer signal.Stop(sigCh)
	go func() {
		stopping := false
		for sig := range sigCh {
			if sig == syscall.SIGHUP {
				if !stopping {
					application.Reload()
				}
				continue
			}
			if stopping {
				logger.Warnf("Received second termination signal (%v); forcing immediate exit", sig)
				os.Exit(130)
			}
			stopping = true
			application.Stop()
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

func cmdASRServer(cfgPath string, args []string) int {
	usage := "Usage: voice-type asr-server <check|start|stop|restart|status|logs|install|uninstall> [-activate] [-runtime podman|docker] [-image IMG] [-model-dir DIR] [-model-file FILE] [-mmproj-file FILE] [-port PORT]"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		return 1
	}

	action := ""
	flagArgs := args
	if !strings.HasPrefix(args[0], "-") {
		action = strings.ToLower(strings.TrimSpace(args[0]))
		flagArgs = args[1:]
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		cfg = config.DefaultConfig()
	}
	opts := asrserver.DefaultOptions(cfg.Asr.HTTPBaseURL)

	fs := flag.NewFlagSet("asr-server", flag.ExitOnError)
	runtimeFlag := fs.String("runtime", opts.Runtime, "Container runtime (podman|docker)")
	imageFlag := fs.String("image", opts.Image, "llama.cpp server container image")
	modelDirFlag := fs.String("model-dir", opts.ModelDir, "Directory containing Qwen3-ASR GGUF files")
	modelFileFlag := fs.String("model-file", opts.ModelFile, "GGUF main model filename")
	mmprojFileFlag := fs.String("mmproj-file", opts.MMProjFile, "GGUF mmproj filename")
	portFlag := fs.Int("port", opts.Port, "Loopback HTTP port")
	activateFlag := fs.Bool("activate", false, "With install: switch config.json to http-asr and reload/restart voice-type.service")
	_ = fs.Parse(flagArgs)

	if action == "" {
		if fs.NArg() == 0 {
			fmt.Fprintln(os.Stderr, usage)
			return 1
		}
		action = strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	}

	opts.Runtime = strings.TrimSpace(*runtimeFlag)
	opts.Image = strings.TrimSpace(*imageFlag)
	opts.ModelDir = config.ExpandHome(strings.TrimSpace(*modelDirFlag))
	opts.ModelFile = strings.TrimSpace(*modelFileFlag)
	opts.MMProjFile = strings.TrimSpace(*mmprojFileFlag)
	opts.Port = *portFlag

	switch action {
	case "check":
		err = asrserver.Check(opts)
	case "start", "up":
		err = asrserver.Start(opts)
	case "stop", "down":
		err = asrserver.Stop(opts)
	case "restart":
		err = asrserver.Restart(opts)
	case "status":
		err = asrserver.Status(opts)
	case "logs":
		err = asrserver.Logs(opts)
	case "install":
		err = asrserver.Install(opts)
		if err == nil {
			if *activateFlag {
				cfg.Asr.Engine = "http-asr"
				cfg.Asr.HTTPBaseURL = fmt.Sprintf("http://127.0.0.1:%d", opts.Port)
				cfg.Asr.HTTPProtocol = "auto"
				if saveErr := config.Save(cfgPath, cfg); saveErr != nil {
					log.Printf("Failed to save config %s: %v", cfgPath, saveErr)
					return 1
				}
				fmt.Printf("Activated http-asr (%s) in %s\n", cfg.Asr.HTTPBaseURL, config.ResolveConfigPath(cfgPath))
				if relErr := service.ReloadIfActive(); relErr != nil {
					log.Printf("Warning: failed to reload %s: %v", service.ServiceName, relErr)
				} else if service.IsActive() {
					fmt.Printf("Reloaded %s\n", service.ServiceName)
				}
			} else if !strings.EqualFold(strings.TrimSpace(cfg.Asr.Engine), "http-asr") {
				fmt.Println("Next: run 'voice-type asr-server install -activate' or switch engine to http-asr in 'voice-type settings'.")
			}
		}
	case "uninstall":
		err = asrserver.Uninstall(opts)
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 1
	}
	if err != nil {
		log.Printf("asr-server %s failed: %v", action, err)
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

	if strings.EqualFold(strings.TrimSpace(cfg.Asr.Engine), "http-asr") {
		if err := asr.NewHTTPASR(cfg.Asr).HealthCheck(); err == nil {
			fmt.Printf("  ASR (%-10s)  : OK (%s, proto=%s)\n", cfg.Asr.Engine, cfg.Asr.HTTPBaseURL, cfg.Asr.HTTPProtocol)
		} else {
			fmt.Printf("  ASR (%-10s)  : NOT REACHABLE (%s: %v)\n", cfg.Asr.Engine, cfg.Asr.HTTPBaseURL, err)
			ok = false
		}
	} else {
		modelDir := cfg.Asr.ResolvedModelDir()
		if err := config.ValidateModelDir(cfg.Asr.Engine, modelDir); err == nil {
			fmt.Printf("  ASR (%-10s)  : OK (%s)\n", cfg.Asr.Engine, modelDir)
		} else {
			fmt.Printf("  ASR (%-10s)  : MISSING (%v)\n", cfg.Asr.Engine, err)
			ok = false
		}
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

	if pyPath, hudErr := notify.CheckLayerShellHUD(); hudErr == nil {
		fmt.Printf("  HUD backend      : OK (GTK3 + GtkLayerShell via %s)\n", pyPath)
	} else {
		fmt.Printf("  HUD backend      : UNAVAILABLE (OSD/sound fallback: %v)\n", hudErr)
	}
	fmt.Printf("  Log file         : %s\n", logger.LogFilePath())

	if ok {
		return 0
	}
	return 1
}

func cmdInitConfig(cfgPath string, args []string) int {
	fs := flag.NewFlagSet("init-config", flag.ExitOnError)
	engine := fs.String("engine", "", "Initial ASR engine (sensevoice|qwen3-asr|http-asr)")
	force := fs.Bool("force", false, "Overwrite existing config file")
	_ = fs.Parse(args)

	p, err := config.SaveDefaultForEngine(cfgPath, *engine, *force)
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
	hwStore := hotwords.NewStore(cfg.Asr.ResolvedHotwordsFile())
	rec.SetHotwordsProvider(func() string {
		return hwStore.CSV(hotwords.DefaultMaxHotwords)
	})
	defer rec.Close()
	text, err := rec.Transcribe(samples, rate)
	if err != nil {
		log.Printf("ASR error: %v", err)
		return 1
	}
	fmt.Printf("ASR (%s, %.2fs): %s\n", cfg.Asr.Language, float64(len(samples))/float64(rate), text)
	return 0
}

func cmdHotword(cfgPath string, args []string) int {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Printf("Config error: %v", err)
		return 1
	}
	hwPath := cfg.Asr.ResolvedHotwordsFile()
	if len(args) == 0 || args[0] == "list" {
		store := hotwords.NewStore(hwPath)
		words := store.Words(hotwords.DefaultMaxHotwords)
		fmt.Printf("Hotwords file: %s\n", hwPath)
		fmt.Printf("Active hotwords (%d/%d): %s\n", len(words), store.Count(), strings.Join(words, ", "))
		raw, err := hotwords.ReadRaw(hwPath)
		if err == nil && strings.TrimSpace(raw) != "" {
			fmt.Println("--- hotwords.txt ---")
			fmt.Print(raw)
		}
		return 0
	}

	switch args[0] {
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: voice-type hotword add <word1> [word2...]")
			return 1
		}
		added, err := hotwords.AddWords(hwPath, args[1:]...)
		if err != nil {
			log.Printf("Failed to update %s: %v", hwPath, err)
			return 1
		}
		if len(added) == 0 {
			fmt.Printf("No new hotwords added (already present in %s)\n", hwPath)
			return 0
		}
		fmt.Printf("Added %d hotword(s) to %s (effective immediately): %s\n", len(added), hwPath, strings.Join(added, ", "))
		return 0
	case "remove", "rm", "del":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: voice-type hotword remove <word>")
			return 1
		}
		removed, err := hotwords.RemoveWord(hwPath, args[1])
		if err != nil {
			log.Printf("Failed to update %s: %v", hwPath, err)
			return 1
		}
		if !removed {
			fmt.Printf("Hotword %q not found in %s\n", args[1], hwPath)
			return 0
		}
		fmt.Printf("Removed %q from %s (effective immediately)\n", args[1], hwPath)
		return 0
	default:
		// Support shorthand: `voice-type learn 黑盒 合入`
		added, err := hotwords.AddWords(hwPath, args...)
		if err != nil {
			log.Printf("Failed to update %s: %v", hwPath, err)
			return 1
		}
		if len(added) == 0 {
			fmt.Printf("No new hotwords added (already present in %s)\n", hwPath)
			return 0
		}
		fmt.Printf("Added %d hotword(s) to %s (effective immediately): %s\n", len(added), hwPath, strings.Join(added, ", "))
		return 0
	}
}
