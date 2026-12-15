# silo-plugin-requests-holyarrs

A [Silo](https://github.com/Silo-Server/silo-server) request router that fulfils movie and series requests through [HolyArrs](https://github.com/HolyArrs/holyarrs).

Silo owns the request (who asked, approval, limits). HolyArrs owns everything after: picking a release, downloading, importing. This plugin sits between them and uses the HolyArrs API directly, not its Sonarr/Radarr emulation.

## What it does

| Silo call | HolyArrs |
|---|---|
| Fulfill (HD) | `POST /api/v1/asks` with the TMDB/TVDB/IMDb id and only the requested seasons |
| Fulfill (4K movie) | Rides on the same ask; once it has a title, adds a **4K** Version with the pick rules chosen in Silo |
| CheckStatus | Ask state (`asked`, `approved`, `available`, `turned_down`), plus download progress from `/api/v1/downloads/view` |
| ListConfigOptions | HolyArrs movie pick rules, for the 4K choice |
| TestConnection | `/api/v1/health` and `/api/v1/pick-rules` with the key |

Declares `supports_seasons` and `reports_download_progress`. 4K series requests are turned away.

4K is off unless the connection's **HolyArrs takes 4K requests** switch (`supports_4k`) is on. Silo reads that same key: with it off, Silo sends no 4K tier at all, so requests don't end up with a failed 4K target beside a finished HD copy. With it on, pick the HolyArrs pick rules for 4K movies.

Target ids the host stores: `ask:<id>`, `title:<id>` (already in the Library and ready), `wait:<title id>` (in the Library, the asked-for copy not on disk yet: done once the movie's main copy, or every aired episode of the requested seasons, is), `4k:<ask id>`, `4k-title:<title id>`.

When HolyArrs can't be reached or answers with a server error (such as the 503 it sends while starting), Fulfill returns an error, so Silo keeps the request approved and retries it with backoff. A refusal (4xx) is a failed target with HolyArrs' own words.

## Set up

1. In HolyArrs: **Settings > API > API keys**, make a key with the **write** scope, as an owner who can manage the Library.
2. Build: `make build-linux` (writes `dist/plugin-linux-amd64`).
3. In Silo: upload the binary as a plugin, then add a request server of kind **HolyArrs** with the HolyArrs address (such as `http://holyarrs:6262`) and the key. Leave **HolyArrs takes 4K requests** off unless you want 4K copies.
4. Point the request routes at it.

## Develop

```sh
make test
make build        # local binary
make build-linux  # the binary to upload to Silo
```
