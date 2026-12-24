#!/bin/bash
# Starts the display, the two socat bridges and chromium (DESIGN §36.3). The first of
# them to exit ends the container, so the worker sees a crash and restarts it.
set -u
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_CACHE_HOME"
rm -f /profile/SingletonLock /profile/SingletonSocket /profile/SingletonCookie

headless=()
if [ "${MADO_HEADLESS:-0}" = 1 ]; then
  headless=(--headless=new)
else
  export DISPLAY=:99
  Xvfb :99 -screen 0 1280x800x24 -nolisten tcp -noreset >/dev/null 2>&1 &
  for _ in $(seq 200); do [ -S /tmp/.X11-unix/X99 ] && break; sleep 0.05; done
fi

# The DevTools socket's name is chosen by the worker at every start (API 2).
case "${MADO_CDP_SOCK:-}" in
  cdp-[0-9a-f]*.sock) ;;
  *) echo "mado: MADO_CDP_SOCK is missing or malformed" >&2; exit 2 ;;
esac
socat "UNIX-LISTEN:/run/mado/${MADO_CDP_SOCK},unlink-early,fork,mode=600" TCP:127.0.0.1:9222 &
socat TCP-LISTEN:3128,bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:/run/mado/proxy.sock &

/usr/lib/chromium/chromium \
  --user-data-dir=/profile \
  --remote-debugging-port=9222 \
  --no-first-run \
  --no-default-browser-check \
  --proxy-server=http://127.0.0.1:3128 \
  --proxy-bypass-list='<-loopback>' \
  --disable-quic \
  --webrtc-ip-handling-policy=disable_non_proxied_udp \
  --disable-background-networking \
  --lang=ja-JP,en-US \
  --window-size=1280,800 \
  "${headless[@]}" \
  "$@" \
  about:blank &

wait -n
code=$?
kill $(jobs -p) 2>/dev/null
exit "$code"
