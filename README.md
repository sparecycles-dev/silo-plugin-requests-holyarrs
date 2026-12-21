# silo-plugin-requests-holyarrs

A [Silo](https://github.com/Silo-Server/silo-server) request router that fulfils movie and series requests through [HolyArrs](https://github.com/HolyArrs/holyarrs).

Silo owns the request (who asked, approval, limits). HolyArrs owns everything after: picking a release, downloading, importing. This plugin sits between them and uses the HolyArrs API directly, not its Sonarr/Radarr emulation.

## What it does

| Silo call | HolyArrs |
|---|---|
| Fulfill (HD) | `POST /api/v1/asks` with the TMDB/TVDB/IMDb id and only the requested seasons |
| Fulfill (4K series) | A second `POST /api/v1/asks` with `four_k: true` and the same seasons |
| Fulfill (4K movie) | Rides on the same ask; once it has a title, adds a **4K** Version with the pick rules chosen in Silo |
| CheckStatus | Ask state (`asked`, `approved`, `available`, `turned_down`), plus download progress from `/api/v1/downloads/view`. While a title HolyArrs has waits, the request's step says why: **Not out yet** (with the date HolyArrs starts getting it), **Waiting for the copy** or **Waiting for episodes**, in place of "Searching" |
| ListConfigOptions | HolyArrs movie pick rules, for the 4K choice |
| TestConnection | `/api/v1/health` and `/api/v1/pick-rules` with the key |

Declares `supports_seasons` and `reports_download_progress`. A 4K series request is a second ask with `four_k` set, on HolyArrs' own 4K line for shows; HolyArrs's refusal (such as no 4K Pick rules) fails only that 4K target.

4K is off unless the connection's **HolyArrs takes 4K requests** switch (`supports_4k`) is on. Silo reads that same key: with it off, Silo sends no 4K tier at all, so requests don't end up with a failed 4K target beside a finished HD copy. With it on, pick the HolyArrs pick rules for 4K movies.

Target ids the host stores: `ask:<id>`, `title:<id>` (already in the Library and ready), `wait:<title id>` (in the Library, the asked-for copy not on disk yet: done once the movie's main copy, or every aired episode of the requested seasons, has a file), `4k:<ask id>`, `4k-title:<title id>`.

When HolyArrs can't be reached or answers with a server error (such as the 503 it sends while starting), Fulfill returns an error, so Silo keeps the request approved and retries it with backoff. The same goes for a used-up weekly ask limit (429): Silo keeps retrying until the limit resets. Any other refusal (4xx) is a failed target with HolyArrs' own words.

## Network access

The plugin makes HTTP calls only to the HolyArrs address saved on the Silo request server, sending that server's API key in the `X-Api-Key` header, and talks to no other service. Like every Silo plugin, it listens only on the local socket the Silo host uses to talk to it; it opens no network-facing ports.

| HolyArrs endpoint | Why |
|---|---|
| `GET /api/v1/health` | Test the connection |
| `GET /api/v1/pick-rules` | Test the key's permissions; list pick rules for the 4K choice |
| `POST /api/v1/asks`, `GET /api/v1/asks/{id}` | Ask for a title and follow the ask |
| `GET /api/v1/titles/{id}`, `GET /api/v1/titles/{id}/episodes` | Check whether a title's copy, or every aired episode of a show's requested seasons, is on disk |
| `POST /api/v1/titles/{id}/versions` | Add the 4K Version, only with 4K switched on |
| `GET /api/v1/downloads/view` | Download progress |

## Set up

1. In HolyArrs: **Settings > API > API keys**, make a key with the **write** scope, as an owner who can manage the Library.
2. In Silo: install the plugin, from the approved community catalog once it is listed there, or upload a binary from the [releases](https://github.com/sparecycles-dev/silo-plugin-requests-holyarrs/releases) (`plugin-<os>-<arch>`).
3. Add a request server of kind **HolyArrs** with the HolyArrs address (such as `http://holyarrs:6262`) and the key. Leave **HolyArrs takes 4K requests** off unless you want 4K copies.
4. Point the request routes at it.

Tested with HolyArrs 1.4.1 and Silo request routing in Standard mode.

Seasons: Silo names requested seasons in TMDB's order, and the ask passes those numbers to HolyArrs as they are. The ready check matches episodes by their TMDB season, so it is right for a show HolyArrs keeps in another order (an episode group), but the ask itself is only right when HolyArrs uses TMDB's order for the show, which is its default.

## Develop

See [CONTRIBUTING.md](CONTRIBUTING.md) for building, testing and releasing.

## Support

Open an [issue](https://github.com/sparecycles-dev/silo-plugin-requests-holyarrs/issues). Report security problems privately; see [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
