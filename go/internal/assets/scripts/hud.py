"""Minimal compact floating HUD capsule for voice-type.

Uses GTK3 + GtkLayerShell (Wayland layer-shell OVERLAY with KeyboardMode.NONE)
so the HUD is guaranteed never to steal keyboard focus or window activation.
"""

from __future__ import annotations

import argparse
import json
import math
import sys
import threading

import cairo
import gi

APP_ID = "io.github.voicetype.hud"

_BAR_ENVELOPE = (0.48, 0.68, 0.84, 0.96, 1.0, 0.96, 0.84, 0.68, 0.48)

_CSS_GTK3 = """
window,
window.background,
window.voice-hud-window {
    background-image: none;
    background-color: rgba(0, 0, 0, 0);
    border: none;
    box-shadow: none;
}
.voice-hud-pill {
    margin: 0;
    background-color: rgba(24, 24, 30, 0.78);
    border: none;
    box-shadow: none;
    border-radius: 16px;
    padding: 6px 14px;
}
.voice-hud-warn {
    color: #fbbf24;
    font-size: 12px;
    font-weight: 500;
}
"""


def _clamp_bottom_percent(value: float) -> float:
    return max(0.0, min(50.0, float(value)))


def _log_stderr(msg: str) -> None:
    sys.stderr.write(msg + "\n")
    sys.stderr.flush()


def _rounded_rect(
    cr: cairo.Context, x: float, y: float, w: float, h: float, r: float
) -> None:
    r = max(0.0, min(r, w / 2.0, h / 2.0))
    cr.new_sub_path()
    cr.arc(x + w - r, y + r, r, -math.pi / 2.0, 0.0)
    cr.arc(x + w - r, y + h - r, r, 0.0, math.pi / 2.0)
    cr.arc(x + r, y + h - r, r, math.pi / 2.0, math.pi)
    cr.arc(x + r, y + r, r, math.pi, 1.5 * math.pi)
    cr.close_path()


def _run_gtk3_layer_shell(bottom_percent: float) -> int:
    try:
        gi.require_version("Gtk", "3.0")
        gi.require_version("Gdk", "3.0")
        gi.require_version("GtkLayerShell", "0.1")
        from gi.repository import Gdk, Gio, GLib, Gtk, GtkLayerShell
    except (ImportError, ValueError) as exc:
        _log_stderr(f"hud unavailable: {exc}")
        return 1

    ok, _ = Gtk.init_check([])
    if not ok or not GtkLayerShell.is_supported():
        _log_stderr("hud unavailable: GtkLayerShell not supported")
        return 1

    class LayerHudApp(Gtk.Application):
        def __init__(self, pct: float) -> None:
            super().__init__(
                application_id=APP_ID,
                flags=Gio.ApplicationFlags.NON_UNIQUE,
            )
            self._bottom_percent = _clamp_bottom_percent(pct)
            self._window: Gtk.Window | None = None
            self._meter: Gtk.DrawingArea | None = None
            self._label: Gtk.Label | None = None
            self._state: str = "listening"
            self._target_level: float = 0.0
            self._history: list[float] = [0.0] * 5
            self._bar_levels: list[float] = [0.0] * len(_BAR_ENVELOPE)
            self._silent_warn: bool = False
            self._phase: float = 0.0
            self._anim_source_id: int | None = None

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

        def _start_anim(self) -> None:
            if self._anim_source_id is None:
                self._anim_source_id = GLib.timeout_add(33, self._tick_anim)

        def _stop_anim(self) -> None:
            if self._anim_source_id is not None:
                GLib.source_remove(self._anim_source_id)
                self._anim_source_id = None

        def _reset_levels(self) -> None:
            self._target_level = 0.0
            self._history = [0.0] * 5
            self._bar_levels = [0.0] * len(_BAR_ENVELOPE)
            self._silent_warn = False

        def _set_warn_visible(self, visible: bool) -> None:
            if self._label is None or self._window is None:
                return
            if visible:
                if not self._label.get_visible():
                    self._label.show()
            else:
                if self._label.get_visible():
                    self._label.hide()
                    self._window.resize(1, 1)

        def _tick_anim(self) -> bool:
            self._phase += 0.30
            for i, env in enumerate(_BAR_ENVELOPE):
                dist = abs(i - 4)
                src = self._history[min(dist, len(self._history) - 1)]
                mod = 0.82 + 0.18 * math.sin(self._phase + i * 1.1)
                target_i = src * env * mod
                cur_i = self._bar_levels[i]
                rate = 0.55 if target_i > cur_i else 0.25
                nxt = cur_i + (target_i - cur_i) * rate
                if nxt < 0.005 and target_i == 0.0:
                    nxt = 0.0
                self._bar_levels[i] = nxt
            if self._meter is not None:
                self._meter.queue_draw()
            return True

        def _draw_meter(self, widget: Gtk.DrawingArea, cr: cairo.Context) -> bool:
            alloc = widget.get_allocation()
            bar_w = 4.0
            gap = 3.5
            count = len(_BAR_ENVELOPE)
            total_w = count * bar_w + (count - 1) * gap
            start_x = (alloc.width - total_w) / 2.0
            center_y = alloc.height / 2.0

            if self._state == "processing":
                cr.set_source_rgba(0.376, 0.647, 0.980, 0.96)  # #60a5fa
            elif self._silent_warn:
                cr.set_source_rgba(0.984, 0.749, 0.141, 0.96)  # #fbbf24
            else:
                cr.set_source_rgba(0.204, 0.827, 0.600, 0.96)  # #34d399

            for i in range(count):
                if self._state == "processing":
                    wave = 0.5 + 0.5 * math.sin(self._phase * 1.15 - i * 0.65)
                    h = 4.0 + wave * 13.0
                elif self._silent_warn:
                    h = 4.0
                else:
                    lvl = self._bar_levels[i]
                    if lvl <= 0.015:
                        h = 3.5
                    else:
                        h = 3.5 + lvl * 16.5
                        h = max(3.5, min(20.0, h))

                x = start_x + i * (bar_w + gap)
                y = center_y - h / 2.0
                _rounded_rect(cr, x, y, bar_w, h, bar_w / 2.0)
                cr.fill()
            return False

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

            meter = Gtk.DrawingArea()
            meter.set_size_request(66, 20)
            meter.set_valign(Gtk.Align.CENTER)
            meter.connect("draw", self._draw_meter)

            label = Gtk.Label(label="无声音")
            label.set_no_show_all(True)
            label.get_style_context().add_class("voice-hud-warn")
            label.hide()

            pill.pack_start(meter, False, False, 0)
            pill.pack_start(label, False, False, 0)
            win.add(pill)

            self.hold()
            win.hide()

            self._window = win
            self._meter = meter
            self._label = label

            _log_stderr(
                f"hud backend=gtk3-layer-shell bottom_percent={self._bottom_percent:.1f}"
            )
            threading.Thread(target=self._read_stdin, daemon=True).start()

        def _apply_command(self, cmd: dict[str, object]) -> bool:
            action = str(cmd.get("action", ""))
            if action == "quit":
                self._stop_anim()
                self.quit()
                return False

            if self._window is None or self._meter is None or self._label is None:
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
                self._stop_anim()
                self._reset_levels()
                self._set_warn_visible(False)
                self._window.hide()
                return False

            if action == "level":
                try:
                    lvl = float(cmd.get("level", 0.0))  # type: ignore[arg-type]
                except (TypeError, ValueError):
                    lvl = 0.0
                lvl = max(0.0, min(1.0, lvl))
                self._target_level = lvl
                self._history.insert(0, lvl)
                if len(self._history) > 5:
                    self._history.pop()
                silent = bool(cmd.get("silent", False))
                self._silent_warn = silent
                if self._state == "listening":
                    self._set_warn_visible(silent)
                return False

            if action == "show":
                prev_state = self._state
                state = str(cmd.get("state", "listening"))
                self._state = "processing" if state == "processing" else "listening"
                if self._state == "listening" and (
                    not self._window.get_visible() or prev_state != "listening"
                ):
                    self._reset_levels()
                elif self._state == "processing":
                    self._silent_warn = False

                self._set_warn_visible(
                    self._state == "listening" and self._silent_warn
                )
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
                self._start_anim()
                self._meter.queue_draw()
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


def main() -> int:
    parser = argparse.ArgumentParser(add_help=False)
    parser.add_argument("--bottom-percent", type=float, default=12.0)
    args, _ = parser.parse_known_args()
    return _run_gtk3_layer_shell(args.bottom_percent)


if __name__ == "__main__":
    sys.exit(main())
