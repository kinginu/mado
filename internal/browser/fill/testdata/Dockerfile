# Development-only stand-in for the project's browser image (runtime track), used by
# the fill integration tests: headless Chromium with DevTools on loopback only. Run it
# with --network host, so 127.0.0.1 is the host's and the test sites are reachable.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends chromium fonts-noto-cjk ca-certificates \
 && rm -rf /var/lib/apt/lists/*
RUN useradd -m mado
USER mado
ENTRYPOINT ["chromium", "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", \
 "--no-default-browser-check", "--remote-debugging-address=127.0.0.1", "--user-data-dir=/tmp/profile", \
 "--lang=ja-JP,en-US", "--window-size=1280,800", "--password-store=basic"]
