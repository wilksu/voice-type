#!/bin/sh
set -eu

if command -v udevadm >/dev/null 2>&1; then
  udevadm control --reload-rules >/dev/null 2>&1 || true
  udevadm trigger /dev/uinput >/dev/null 2>&1 || true
fi

cat <<'EOF'
voice-type installed to /opt/voice-type (CLI: /usr/bin/voice-type).
Next steps (run as your normal desktop user):
  1. Add yourself to the input group (first time only, then log out and back in):
       sudo usermod -aG input "$USER"
  2. Download an ASR model (or place one manually) and enable the user service:
       voice-type download-model
       voice-type service install
  3. Verify setup:
       voice-type doctor
EOF
