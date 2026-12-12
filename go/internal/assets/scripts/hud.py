"""Minimal flat floating HUD capsule for voice-type.

Prefers GTK3 + GtkLayerShell (Wayland layer-shell OVERLAY with KeyboardMode.NONE)
so the HUD is guaranteed never to steal keyboard focus or window activation.
Falls back to GTK4 window only when GtkLayerShell is unavailable.
"""

from __future__ import annotations

import argparse
import json
import sys
import threading

import cairo
import gi

APP_ID = "io.github.voicetype.hud"

_CSS_COMMON = """
.voice-hud-pill {
    margin: 0;
    background-color: rgba(28, 28, 34, 0.72);
    border: none;
    box-shadow: none;
    border-radius: 18px;
    padding: 6px 14px;
}
.voice-hud-dot {
    min-width: 8px;
    min-height: 8px;
    border-radius: 4px;
}
.voice-hud-dot.listening {
    background-color: #34d399;
}
.voice-hud-dot.processing {
    background-color: #60a5fa;
}
.voice-hud-label {
    color: #f4f4f5;
    font-size: 13px;
    font-weight: 500;
}
"""

_CSS_GTK3 = (
    """
window,
window.background,
window.voice-hud-window {
    background-image: none;
    background-color: rgba(0, 0, 0, 0);
    border: none;
    box-shadow: none;
}
"""
    + _CSS_COMMON
)

_CSS_GTK4 = (
    """
window,
window.background,
window.voice-hud-window {
    background: none;
    background-color: transparent;
    border: none;
    box-shadow: none;
    outline: none;
}
"""
    + _CSS_COMMON
)


def _clamp_bottom_percent(value: float) -> float:
    return max(0.0, min(50.0, float(value)))


def _log_stderr(msg: str) -> None:
    sys.stderr.write(msg + "\n")
    sys.stderr.flush()


def _try_run_gtk3_layer_shell(bottom_percent: float) -> int | None:
    try:
        gi.require_version("Gtk", "3.0")
        gi.require_version("Gdk", "3.0")
        gi.require_version("GtkLayerShell", "0.1")
        from gi.repository import Gdk, Gio, GLib, Gtk, GtkLayerShell
    except (ImportError, ValueError):
        return None

    ok, _ = Gtk.init_check([])
    if not ok or not GtkLayerShell.is_supported():
        return None

    class LayerHudApp(Gtk.Application):
        def __init__(self, pct: float) -> None:
            super().__init__(
                application_id=APP_ID,
                flags=Gio.ApplicationFlags.NON_UNIQUE,
            )
            self._bottom_percent = _clamp_bottom_percent(pct)
            self._window: Gtk.Window | None = None
            self._dot: Gtk.Box | None = None
            self._label: Gtk.Label | None = None

        def _compute_bottom_margin(self, win: Gtk.Window) -> int:
            display = win.get_display() or Gdk.Display.get_default()
            height = 1080
            if display is not None:
                monitor = display.get_primary_monitor()
                if monitor is None and display.get_n_monitors() > 0:
                    monitor = display.get_monitor(0)
                if monitor is not None:
                    geom = monitor.get_geometry()
                    if geom.height > 0:
                        height = geom.height
            return max(16, int(height * (self._bottom_percent / 100.0)))

        @staticmethod
        def _make_click_through(win: Gtk.Window, *_args: object) -> None:
            empty = cairo.Region()
            win.input_shape_combine_region(empty)
            gdk_win = win.get_window()
            if gdk_win is not None:
                gdk_win.input_shape_combine_region(empty, 0, 0)

        def do_activate(self) -> None:
            if self._window is not None:
                return

            win = Gtk.Window(application=self)
            win.set_title("voice-type")
            win.set_decorated(False)
            win.set_resizable(False)
            win.set_accept_focus(False)
            win.set_focus_on_map(False)
            win.set_skip_taskbar_hint(True)
            win.set_skip_pager_hint(True)

            screen = win.get_screen()
            if screen is not None:
                visual = screen.get_rgba_visual()
                if visual is not None:
                    win.set_visual(visual)
                provider = Gtk.CssProvider()
                provider.load_from_data(_CSS_GTK3.encode("utf-8"))
                Gtk.StyleContext.add_provider_for_screen(
                    screen, provider, Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION
                )
            win.set_app_paintable(True)
            win.get_style_context().add_class("voice-hud-window")

            GtkLayerShell.init_for_window(win)
            GtkLayerShell.set_layer(win, GtkLayerShell.Layer.OVERLAY)
            GtkLayerShell.set_keyboard_mode(win, GtkLayerShell.KeyboardMode.NONE)
            GtkLayerShell.set_exclusive_zone(win, -1)
            GtkLayerShell.set_namespace(win, "voice-type-hud")
            GtkLayerShell.set_anchor(win, GtkLayerShell.Edge.BOTTOM, True)
            GtkLayerShell.set_margin(
                win, GtkLayerShell.Edge.BOTTOM, self._compute_bottom_margin(win)
            )

            win.connect("realize", self._make_click_through)
            win.connect("map", self._make_click_through)
            win.connect("size-allocate", self._make_click_through)

            pill = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
            pill.get_style_context().add_class("voice-hud-pill")
            pill.set_valign(Gtk.Align.CENTER)
            pill.set_halign(Gtk.Align.CENTER)

            dot = Gtk.Box()
            dot.set_size_request(8, 8)
            dot.get_style_context().add_class("voice-hud-dot")
            dot.get_style_context().add_class("listening")
            dot.set_valign(Gtk.Align.CENTER)

            label = Gtk.Label(label="正在聆听...")
            label.get_style_context().add_class("voice-hud-label")

            pill.pack_start(dot, False, False, 0)
            pill.pack_start(label, False, False, 0)
            win.add(pill)

            self.hold()
            win.hide()

            self._window = win
            self._dot = dot
            self._label = label

            _log_stderr(
                f"hud backend=gtk3-layer-shell bottom_percent={self._bottom_percent:.1f}"
            )
            threading.Thread(target=self._read_stdin, daemon=True).start()

        def _apply_command(self, cmd: dict[str, object]) -> bool:
            action = str(cmd.get("action", ""))
            if action == "quit":
                self.quit()
                return False

            if self._window is None or self._dot is None or self._label is None:
                return False

            if action == "config":
                if "bottom_percent" in cmd:
                    try:
                        self._bottom_percent = _clamp_bottom_percent(
                            float(cmd["bottom_percent"])  # type: ignore[arg-type]
                        )
                        GtkLayerShell.set_margin(
                            self._window,
                            GtkLayerShell.Edge.BOTTOM,
                            self._compute_bottom_margin(self._window),
                        )
                    except (TypeError, ValueError):
                        pass
                return False

            if action == "hide":
                self._window.hide()
                return False

            if action == "show":
                state = str(cmd.get("state", "listening"))
                text = str(cmd.get("text", "正在聆听..."))
                ctx = self._dot.get_style_context()
                ctx.remove_class("listening")
                ctx.remove_class("processing")
                ctx.add_class("processing" if state == "processing" else "listening")
                self._label.set_text(text)
                GtkLayerShell.set_keyboard_mode(
                    self._window, GtkLayerShell.KeyboardMode.NONE
                )
                GtkLayerShell.set_margin(
                    self._window,
                    GtkLayerShell.Edge.BOTTOM,
                    self._compute_bottom_margin(self._window),
                )
                if not self._window.get_visible():
                    self._window.show_all()
                self._make_click_through(self._window)
            return False

        def _read_stdin(self) -> None:
            for line in sys.stdin:
                line = line.strip()
                if not line:
                    continue
                try:
                    cmd = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if isinstance(cmd, dict):
                    GLib.idle_add(self._apply_command, cmd)
            GLib.idle_add(self.quit)

    app = LayerHudApp(bottom_percent)
    return app.run(None)


def _run_gtk4_fallback() -> int:
    gi.require_version("Gtk", "4.0")
    gi.require_version("Gdk", "4.0")
    from gi.repository import Gdk, Gio, GLib, Gtk

    class HudApp(Gtk.Application):
        """GTK4 fallback capsule window."""

        def __init__(self) -> None:
            super().__init__(
                application_id=APP_ID,
                flags=Gio.ApplicationFlags.NON_UNIQUE,
            )
            self._window: Gtk.Window | None = None
            self._dot: Gtk.Box | None = None
            self._label: Gtk.Label | None = None

        def do_activate(self) -> None:
            if self._window is not None:
                return

            provider = Gtk.CssProvider()
            provider.load_from_data(_CSS_GTK4.encode("utf-8"))
            display = Gdk.Display.get_default()
            if display is not None:
                Gtk.StyleContext.add_provider_for_display(
                    display, provider, Gtk.STYLE_PROVIDER_PRIORITY_USER
                )

            win = Gtk.Window(application=self)
            win.set_title("voice-type")
            win.set_decorated(False)
            win.set_resizable(False)
            win.set_can_focus(False)
            win.set_focusable(False)
            win.add_css_class("voice-hud-window")
            win.connect("map", self._make_click_through)

            pill = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
            pill.add_css_class("voice-hud-pill")
            pill.set_valign(Gtk.Align.CENTER)
            pill.set_halign(Gtk.Align.CENTER)

            dot = Gtk.Box()
            dot.add_css_class("voice-hud-dot")
            dot.add_css_class("listening")
            dot.set_valign(Gtk.Align.CENTER)

            label = Gtk.Label(label="正在聆听...")
            label.add_css_class("voice-hud-label")

            pill.append(dot)
            pill.append(label)
            win.set_child(pill)

            self.hold()
            win.set_visible(False)

            self._window = win
            self._dot = dot
            self._label = label

            _log_stderr("hud backend=gtk4-fallback")
            threading.Thread(target=self._read_stdin, daemon=True).start()

        @staticmethod
        def _make_click_through(win: Gtk.Window) -> None:
            surface = win.get_surface()
            if surface is not None:
                surface.set_input_region(cairo.Region())

        def _apply_command(self, cmd: dict[str, object]) -> bool:
            action = str(cmd.get("action", ""))
            if action == "quit":
                self.quit()
                return False

            if self._window is None or self._dot is None or self._label is None:
                return False

            if action == "hide":
                self._window.set_visible(False)
                return False

            if action == "show":
                state = str(cmd.get("state", "listening"))
                text = str(cmd.get("text", "正在聆听..."))
                self._dot.remove_css_class("listening")
                self._dot.remove_css_class("processing")
                self._dot.add_css_class(
                    "processing" if state == "processing" else "listening"
                )
                self._label.set_text(text)
                self._window.set_visible(True)
                self._make_click_through(self._window)
            return False

        def _read_stdin(self) -> None:
            for line in sys.stdin:
                line = line.strip()
                if not line:
                    continue
                try:
                    cmd = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if isinstance(cmd, dict):
                    GLib.idle_add(self._apply_command, cmd)
            GLib.idle_add(self.quit)

    app = HudApp()
    return app.run(None)


def main() -> int:
    parser = argparse.ArgumentParser(add_help=False)
    parser.add_argument("--bottom-percent", type=float, default=12.0)
    args, _ = parser.parse_known_args()

    rc = _try_run_gtk3_layer_shell(args.bottom_percent)
    if rc is not None:
        return rc
    return _run_gtk4_fallback()


if __name__ == "__main__":
    sys.exit(main())
