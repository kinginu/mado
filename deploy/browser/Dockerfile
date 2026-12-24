# The browser image of DESIGN §36.3: Debian's chromium on a virtual display, bridged to
# the worker by socat. Built locally by `mado browser build-image`; never pushed.
ARG BASE=debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
FROM ${BASE}

ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      chromium xvfb socat tini \
      fonts-noto-cjk fonts-noto-color-emoji fonts-liberation fonts-dejavu-core \
 && apt-get clean \
 && dpkg --purge --force-depends $(dpkg-query -W -f='${Package}\n' 'libgl1-mesa-dri' 'mesa-libgallium' 'libllvm*' 'libz3-*' 2>/dev/null) \
 && rm -rf /var/lib/apt/lists/* /usr/share/doc/* /usr/share/man/* /usr/share/info/* \
 && fc-cache -f \
 && mkdir -p /etc/mado-browser /profile /downloads /uploads /run/mado \
 && dpkg-query -W -f='${Version}\n' chromium > /etc/mado-browser/chromium-version \
 && useradd --uid 10001 --home-dir /tmp/home --no-create-home --shell /usr/sbin/nologin mado \
 && chmod 1777 /profile /downloads /run/mado

COPY policies.json /etc/chromium/policies/managed/mado.json
COPY entrypoint.sh /usr/local/bin/mado-browser-entrypoint
RUN chmod 0644 /etc/chromium/policies/managed/mado.json && chmod 0755 /usr/local/bin/mado-browser-entrypoint

# The worker checks these before it advertises the browser (browserReady).
LABEL org.mado.browser.api="2" org.mado.browser.socat="1" org.mado.browser.base="debian:trixie-slim"

USER 10001:10001
ENV HOME=/tmp/home XDG_CONFIG_HOME=/tmp/home/.config XDG_CACHE_HOME=/tmp/home/.cache
ENTRYPOINT ["/usr/bin/tini", "-g", "--", "/usr/local/bin/mado-browser-entrypoint"]
