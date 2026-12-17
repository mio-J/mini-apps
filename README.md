# mini-apps

Static mini web apps hosted on GitHub Pages. Each app lives in its own folder.

- heartbeat-bpm: tap-tempo heart rate (BPM) tool, installable as a PWA.

- pica-reader: PicaCG comic reader (PWA), scroll / paged reading, resume progress. See pica-reader/README.md for the optional proxy.
- jm-reader: JM comic reader (PWA), no login needed, scrambled images restored in-browser.
- copy-reader: Copymanga reader (PWA), no login needed. Needs the Cloudflare Worker in pica-reader/worker.js (shared with pica-reader; redeploy it after updating).
- remote-claude: link only (icon + hub entry) to a private service on a Tailscale address; the service code is not in this repo.
