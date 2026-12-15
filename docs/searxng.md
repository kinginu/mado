# A local SearXNG for web_search

`web_search` can use a [SearXNG](https://docs.searxng.org/) instance: a metasearch engine
that asks several public engines and answers in JSON. mado calls it from the hub, so it
must be reachable from the hub host. This page sets one up on the hub host itself, bound
to 127.0.0.1 so nothing else can use it.

## Settings

Make a directory for the configuration and write `settings.yml` into it:

```sh
mkdir -p ~/searxng
cat > ~/searxng/settings.yml <<EOF
use_default_settings: true
server:
  secret_key: "$(openssl rand -hex 32)"
  limiter: false      # the limiter needs Valkey and only matters for a public instance
  image_proxy: false
search:
  formats:
    - html
    - json            # mado reads the JSON API; without it SearXNG answers 403
engines:              # engines the defaults leave off; the others stay as they are
  - name: google
    disabled: false
  - name: bing
    disabled: false
  - name: brave
    disabled: false
EOF
```

`use_default_settings: true` keeps SearXNG's defaults for everything not named here.
Its default web engines are DuckDuckGo, Wikipedia, GitHub and Stack Overflow among others;
`engines` above turns Google, Bing and Brave on as well. Each entry merges into the
default engine of that name, so `disabled: true` turns one off the same way.

## Run it

```sh
docker run -d --name searxng --restart unless-stopped \
  -p 127.0.0.1:8888:8080 \
  -v ~/searxng:/etc/searxng \
  searxng/searxng:latest
```

`-p 127.0.0.1:8888:8080` publishes the container's port on the loopback address only.
The container changes the owner of the mounted directory to its own user (uid 977); edit
`settings.yml` with `sudo` afterwards and restart the container (`docker restart searxng`).

## Check it

```sh
curl -s 'http://127.0.0.1:8888/search?q=golang+net%2Fhttp+timeout&format=json' |
  python3 -c 'import json,sys; d=json.load(sys.stdin); print(len(d["results"]), "results"); [print(r["engines"], r["url"]) for r in d["results"][:5]]'
```

Expect a few dozen results with the engines that found each. A 403 means `json` is
missing from `search.formats`. `unresponsive_engines` in the answer lists engines that
refused or timed out; Google often refuses automated queries, and the others still answer.

## Point mado at it

In the hub's `hub.toml`:

```toml
[chat.tools.search]
kind = "searxng"
base_url = "http://127.0.0.1:8888"
allow_private = true   # 127.0.0.1 is a loopback address, which mado refuses otherwise
```

Restart the hub. `web_search` is offered to light chats and Claude Code chats (code
sessions use Claude Code's own `WebSearch`); nothing is needed on the workers, which relay
the calls to the hub. While a backend is configured, `fetch_url` refuses search engine
result pages (a Google or Bing search URL) and points the model to the web search tool.

## An instance you already run

The Docker steps above are only needed when there is no SearXNG yet. For an instance on the
LAN or the tailnet, check that it answers JSON and point `base_url` at it:

```sh
curl -s 'https://searxng.example.ts.net/search?q=test&format=json' | head -c 200
```

```toml
[chat.tools.search]
kind = "searxng"
base_url = "https://searxng.example.ts.net"
allow_private = true   # tailnet and LAN addresses count as private
```

mado sends the query without a category, so only the engines of the instance's `general`
category answer. A 403 means the instance has the `json` format turned off.
