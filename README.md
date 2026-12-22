# mini-apps

Static mini web apps hosted on GitHub Pages. Each app lives in its own folder.

- heartbeat-bpm: tap-tempo heart rate (BPM) tool, installable as a PWA.

- pica-reader: PicaCG comic reader (PWA), scroll / paged reading, resume progress. See pica-reader/README.md for the optional proxy.
- jm-reader: JM comic reader (PWA), no login needed, scrambled images restored in-browser.
- copy-reader: Copymanga reader (PWA), no login needed. Needs the Cloudflare Worker in pica-reader/worker.js (shared with pica-reader; redeploy it after updating).
- novel-reader: Web-novel reader (PWA), no login needed. Source: piaotia.com, fetched through the generic `/_p` proxy of the Cloudflare Worker in pica-reader/worker.js (shared; parsing is done in the page, so new sources never need a Worker change).
- remote-claude: link only (icon + hub entry) to a private service on a Tailscale address; the service code is not in this repo.
- anime-reader: Anime tracker/player (PWA). Metadata comes straight from the Bangumi API (CORS-enabled, phone fetches it directly); source search/episodes/video-URL resolving is delegated to a KazumiWeb server (Docker, Kazumi rule engine) behind a tiny CORS forwarder, reachable only via Tailscale. Video is played directly from the source CDN when possible, falling back to KazumiWeb's /proxy.
- movie-db: Movie database browser (PWA) on the TMDB API (CORS-enabled, called straight from the phone). Ratings, reviews, overview, cast, trailers, where-to-watch (by region), charts, discover filters, personal watchlist. The user supplies their own free TMDB API key in the app (stored locally only).
- wallpaper: Wallpaper browser (PWA) for Wallhaven + Bing daily. Wallhaven's API has no CORS header, so JSON is fetched through the Cloudflare Worker generic proxy `/_p` (fallback: a public relay); requests are serialized, cached locally and backed off on 429 (note: the Worker adds max-age=300 even to 429s, so the app fetches with cache:'no-store'). Images load directly; saving uses fetch+Web Share (image hosts send CORS *).
- cn-proxy: small Go forwarder meant to run on a mainland-China server (key-protected, host allowlist, Tailscale-only) for sites that only serve mainland IPs; used by novel-reader's "笔趣阁" source.
