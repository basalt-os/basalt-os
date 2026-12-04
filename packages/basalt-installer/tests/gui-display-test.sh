#!/usr/bin/env bash
# Unit test of live/.../gui-display-plan: which display the graphical
# installer takes and at which scale, from sample `wlr-randr` outputs.
set -euo pipefail
plan="$(dirname "$0")/../live/mkosi.extra/usr/libexec/basalt-installer/gui-display-plan"
fail=0
out() { # name WxH mmW enabled [more mode lines]
  printf '%s "%s"\n  Physical size: %sx100 mm\n  Enabled: %s\n  Modes:\n    %s px, 60.000000 Hz (preferred, current)\n  Position: 0,0\n  Transform: normal\n  Scale: 1.000000\n' "$1" "$1" "$3" "$4" "$2"
}
expect() { # description, expected output, input
  local got
  got="$(printf '%s' "$3" | "$plan" | paste -sd'|')"
  if [[ "$got" == "$2" ]]; then echo "PASS $1: $got"; else echo "FAIL $1: got '$got', want '$2'"; fail=1; fi
}
expect "laptop panel (3K, 14 inch) and a 4K monitor" "use eDP-1 2.00|off HDMI-A-1" \
  "$(out HDMI-A-1 3840x2160 597 yes; out eDP-1 2880x1800 302 yes)"
expect "laptop panel (1080p, 13 inch) and a 1440p monitor" "use eDP-1 1.25|off DP-2" \
  "$(out eDP-1 1920x1080 294 yes; out DP-2 2560x1440 597 yes)"
expect "two monitors: the largest" "use DP-1 1.00|off HDMI-A-1" \
  "$(out HDMI-A-1 1920x1080 531 yes; out DP-1 2560x1440 597 yes)"
expect "4K 27 inch monitor alone" "use DP-1 1.50" "$(out DP-1 3840x2160 597 yes)"
expect "virtual display, size unknown" "use Virtual-1 1.00" "$(out Virtual-1 1280x800 0 yes)"
expect "two virtual heads" "use Virtual-2 1.00|off Virtual-1" "$(out Virtual-1 1280x800 0 yes; out Virtual-2 1920x1080 0 yes)"
expect "a disabled internal panel (lid closed) is not used" "use HDMI-A-1 1.00" \
  "$(out eDP-1 2880x1800 302 no; out HDMI-A-1 1920x1080 531 yes)"
expect "projector reporting only its aspect ratio" "use HDMI-A-1 1.00" "$(out HDMI-A-1 1280x720 16 yes)"
if printf '' | "$plan" >/dev/null 2>&1; then echo "FAIL no outputs: success"; fail=1; else echo "PASS no outputs: no plan"; fi
exit "$fail"
