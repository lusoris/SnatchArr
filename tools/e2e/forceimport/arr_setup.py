# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Set up the real Sonarr and Radarr of tools/e2e/forceimport_live.sh and grab one release each.

    python3 -I arr_setup.py WORK PLANT
    python3 -I arr_setup.py WORK --check-keys

The API keys come from the environment (SNATCHARR_LIVE_KEY_SONARR, SNATCHARR_LIVE_KEY_RADARR),
never from a file. Both forms end by checking that no regular file below WORK (dl left out:
media and the app libraries) holds either key; the second form runs only that check. WORK holds the download client password (client.pass) and the .torrent files
under WORK/dl/torrents. SNATCHARR_FORCEIMPORT_CLIENT (qbittorrent by default, or transmission)
picks the client. Each app gets a root folder, that client as download client and one library
entry (Breaking Bad, tvdb 81189; The Matrix, tmdb 603). The
release push names the item by ID under a title the parser cannot match, so grab history is
the only link: the queue item blocks with the ID-match note. Writes WORK/live.json (no key), the input
of TestLiveForceImport, with the planted case of PLANT (second-line, skip) applied.

A second release per app has a parseable title and torrent data the client never finds
(WORK/<app>-stalled.hash holds the hashes), so it stays downloading without progress: Sonarr
gets a missing episode of the same series, Radarr a second movie (Fight Club, tmdb
550, in no collection), since a second release for 603 is refused while its first is queued, and
a movie of the Matrix collection would race the collection refresh that adding 603
starts. WORK/stalled.json
is the input of TestLiveStalledRemoval and verify_removal.py, with the planted case of PLANT
(keep, noblock) applied; the seeded plant puts the data in the save path, so the item
completes.
"""

import json
import os
import stat
import sys
import time
import urllib.error
import urllib.request

SONARR = f"http://127.0.0.1:{os.environ.get('SONARR_PORT', '18201')}"
RADARR = f"http://127.0.0.1:{os.environ.get('RADARR_PORT', '18202')}"
QBIT_PORT = int(os.environ.get("QBITTORRENT_PORT", "18203"))
CLIENT = os.environ.get("SNATCHARR_FORCEIMPORT_CLIENT", "qbittorrent")
SONARR_TITLE = "Totally Unrelated Show S01E02 1080p WEB-DL x264-SNATCH"
RADARR_TITLE = "Ganz Anderer Film 1999 1080p WEB-DL x264-SNATCH"
SONARR_STALLED_TITLE = "Breaking Bad S01E03 1080p WEB-DL x264-SNATCH"
RADARR_STALLED_TITLE = "Fight Club 1999 1080p WEB-DL x264-SNATCH"
EXTRA_LINE = "Not an upgrade for existing episode file(s)"
KEY_SCAN_MAX_FILES = 200
KEY_SCAN_BLOCK = 65536


class SetupError(Exception):
    """A step failed; the __main__ entry point prints it and exits non-zero."""


def call(base, key, method, path, body=None):
    """Send one JSON request to an *arr and return the decoded body; raise SetupError on an HTTP error."""
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(
        base + path,
        data=data,
        method=method,
        headers={"X-Api-Key": key, "Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return json.loads(resp.read() or b"null")
    except urllib.error.HTTPError as err:
        raise SetupError(
            f"forceimport-live: {method} {path}: HTTP {err.code}: {err.read()[:400]!r}"
        )


def wait_ready(base, key):
    """Wait up to 90 s until the app answers its status API; raise SetupError otherwise."""
    req = urllib.request.Request(
        base + "/api/v3/system/status", headers={"X-Api-Key": key}
    )
    for _ in range(90):
        try:
            with urllib.request.urlopen(req, timeout=5):
                return
        except urllib.error.URLError, OSError:
            time.sleep(1)
    raise SetupError(f"forceimport-live: {base} did not serve its API within 90 s")


def download_client(password, kind):
    """Return the download-client payload of the chosen client for the *arr kind (sonarr or radarr)."""
    tv = kind == "sonarr"
    category = ("tvCategory", "tv-sonarr") if tv else ("movieCategory", "radarr")
    if CLIENT == "transmission":
        # The directory field names the download folder outright and excludes a category,
        # so Transmission seeds the shared /downloads like qBittorrent's save path.
        directory = "tvDirectory" if tv else "movieDirectory"
        fields = [
            {"name": "host", "value": "transmission"},
            {"name": "port", "value": 9091},
            {"name": "urlBase", "value": "/transmission/"},
            {"name": "username", "value": "snatch"},
            {"name": "password", "value": password},
            {"name": category[0], "value": ""},
            {"name": directory, "value": "/downloads"},
        ]
        return client_payload(
            "transmission", "Transmission", "TransmissionSettings", fields
        )
    fields = [
        {"name": "host", "value": "qbittorrent"},
        {"name": "port", "value": QBIT_PORT},
        {"name": "username", "value": "admin"},
        {"name": "password", "value": password},
        {"name": category[0], "value": category[1]},
    ]
    return client_payload("qbittorrent", "QBittorrent", "QBittorrentSettings", fields)


def client_payload(name, implementation, contract, fields):
    """Return the *arr download-client body for the torrent client with the given settings fields."""
    return {
        "name": name,
        "implementation": implementation,
        "configContract": contract,
        "protocol": "torrent",
        "enable": True,
        "priority": 1,
        "removeCompletedDownloads": False,
        "removeFailedDownloads": False,
        "fields": fields,
    }


def setup_sonarr(key, client_pass):
    """Give Sonarr a root folder, the download client and the Breaking Bad series (tvdb 81189)."""
    call(SONARR, key, "POST", "/api/v3/rootfolder", {"path": "/downloads/library/tv"})
    call(
        SONARR,
        key,
        "POST",
        "/api/v3/downloadclient",
        download_client(client_pass, "sonarr"),
    )
    series = call(SONARR, key, "GET", "/api/v3/series/lookup?term=tvdb:81189")[0]
    series.update(
        qualityProfileId=1,
        rootFolderPath="/downloads/library/tv",
        monitored=True,
        seasonFolder=True,
        addOptions={
            "monitor": "all",
            "searchForMissingEpisodes": False,
            "searchForCutoffUnmetEpisodes": False,
        },
    )
    call(SONARR, key, "POST", "/api/v3/series", series)


def setup_radarr(key, client_pass):
    """Give Radarr a root folder, the download client and the movies tmdb 603 and 550."""
    call(
        RADARR, key, "POST", "/api/v3/rootfolder", {"path": "/downloads/library/movies"}
    )
    call(
        RADARR,
        key,
        "POST",
        "/api/v3/downloadclient",
        download_client(client_pass, "radarr"),
    )
    movie = call(RADARR, key, "GET", "/api/v3/movie/lookup/tmdb?tmdbId=603")
    movie.update(
        qualityProfileId=1,
        rootFolderPath="/downloads/library/movies",
        monitored=True,
        minimumAvailability="released",
        addOptions={"searchForMovie": False},
    )
    call(RADARR, key, "POST", "/api/v3/movie", movie)
    stalled = call(RADARR, key, "GET", "/api/v3/movie/lookup/tmdb?tmdbId=550")
    if stalled.get("collection"):
        raise SetupError(
            f"forceimport-live: tmdb 550 belongs to a collection: {stalled['collection']}"
        )
    stalled.update(
        qualityProfileId=1,
        rootFolderPath="/downloads/library/movies",
        monitored=True,
        minimumAvailability="released",
        addOptions={"searchForMovie": False},
    )
    call(RADARR, key, "POST", "/api/v3/movie", stalled)


def push(base, key, title, torrent, ids):
    # No size: the push would be refused as smaller than the quality's minimum.
    """Push a release by ID and wait until the app approves it; raise SetupError when it never does."""
    release = {
        "title": title,
        "downloadUrl": f"http://files:8080/torrents/{torrent}",
        "protocol": "torrent",
        "publishDate": "2026-10-18T00:00:00Z",
        **ids,
    }
    for _ in range(30):
        out = call(base, key, "POST", "/api/v3/release/push", release)
        out = out[0] if isinstance(out, list) else out
        if out.get("approved"):
            return
        # The series or movie metadata may still be refreshing right after the add.
        time.sleep(2)
    raise SetupError(
        f"forceimport-live: {base} refused the push of {title}: {out.get('rejections')}"
    )


def wait_blocked(base, key, download_id):
    """Wait until the download is queued as importBlocked; raise SetupError after the bound."""
    lines = []
    for _ in range(60):
        for rec in call(base, key, "GET", "/api/v3/queue?pageSize=50")["records"]:
            if rec.get("downloadId", "").lower() != download_id:
                continue
            lines = [
                m for s in rec.get("statusMessages", []) for m in s.get("messages", [])
            ]
            if rec.get("trackedDownloadState") == "importBlocked":
                return
        time.sleep(2)
    raise SetupError(
        f"forceimport-live: {base} queue shows no importBlocked item for {download_id}: {lines}"
    )


def wait_queued(base, key, download_id, state):
    """Wait until the item is queued; with state, until it also has that tracked state."""
    seen = []
    for _ in range(60):
        for rec in call(base, key, "GET", "/api/v3/queue?pageSize=50")["records"]:
            if rec.get("downloadId", "").lower() != download_id:
                continue
            seen = [rec.get("trackedDownloadState")]
            if state is None or rec.get("trackedDownloadState") == state:
                return
        time.sleep(2)
    raise SetupError(
        f"forceimport-live: {base} queue shows no {state} item for {download_id}: {seen}"
    )


def write_json(path, value):
    """Write value as JSON to path, readable by the owner only."""
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(value, f)


def read_keys():
    """Return the *arr API keys from the environment; raise SetupError when one is missing."""
    keys = {}
    for kind in ("sonarr", "radarr"):
        name = f"SNATCHARR_LIVE_KEY_{kind.upper()}"
        keys[kind] = os.environ.get(name, "")
        if not keys[kind]:
            raise SetupError(f"forceimport-live: {name} is not set")
    return keys


def read_state(work):
    """Read the API keys (environment), download client password and torrent hashes of the run."""

    def read(name):
        """Return the stripped content of a file in work."""
        with open(os.path.join(work, name), encoding="utf-8") as f:
            return f.read().strip()

    return {
        "keys": read_keys(),
        "client_pass": read("client.pass"),
        "hashes": {"sonarr": read("sonarr.hash"), "radarr": read("radarr.hash")},
        "stalled": {
            "sonarr": read("sonarr-stalled.hash"),
            "radarr": read("radarr-stalled.hash"),
        },
    }


def push_releases(keys):
    """Push the ID-matched release and the stalled release to Sonarr and Radarr."""
    push(SONARR, keys["sonarr"], SONARR_TITLE, "sonarr.torrent", {"tvdbId": 81189})
    push(RADARR, keys["radarr"], RADARR_TITLE, "radarr.torrent", {"tmdbId": 603})
    push(
        SONARR,
        keys["sonarr"],
        SONARR_STALLED_TITLE,
        "sonarr-stalled.torrent",
        {"tvdbId": 81189},
    )
    push(
        RADARR,
        keys["radarr"],
        RADARR_STALLED_TITLE,
        "radarr-stalled.torrent",
        {"tmdbId": 550},
    )


def wait_queues(state, plant):
    """Wait until each ID-matched item is blocked and each stalled item is queued (downloading unless seeded)."""
    keys = state["keys"]
    wait_blocked(SONARR, keys["sonarr"], state["hashes"]["sonarr"])
    wait_blocked(RADARR, keys["radarr"], state["hashes"]["radarr"])
    # The seeded plant completes the item, so it only has to be queued.
    want = None if plant == "seeded" else "downloading"
    wait_queued(SONARR, keys["sonarr"], state["stalled"]["sonarr"], want)
    wait_queued(RADARR, keys["radarr"], state["stalled"]["radarr"], want)


def live_cases(state, plant):
    """Return the TestLiveForceImport cases, with the second-line or skip plant applied."""
    cases = []
    for kind, base in (("sonarr", SONARR), ("radarr", RADARR)):
        case = {
            "kind": kind,
            "url": base,
            "download_id": state["hashes"][kind],
            "files": 1,
        }
        if plant == "second-line":
            case["extra_line"] = EXTRA_LINE
        if plant == "skip":
            case["skip_import"] = True
        cases.append(case)
    return cases


def stalled_cases(state, plant):
    """Return the TestLiveStalledRemoval cases, with the keep or noblock plant applied."""
    return [
        {
            "kind": kind,
            "url": base,
            "download_id": state["stalled"][kind],
            "skip_removal": plant == "keep",
            "no_blocklist": plant == "noblock",
            "title": title,
        }
        for kind, base, title in (
            ("sonarr", SONARR, SONARR_STALLED_TITLE),
            ("radarr", RADARR, RADARR_STALLED_TITLE),
        )
    ]


# Replace longer keys first so overlapping values cannot leave a suffix.
def redact(text, keys):
    """Hide non-empty API key values in diagnostic text."""
    for key in sorted((key for key in keys if key), key=len, reverse=True):
        text = text.replace(key, "<key>")
    return text


def walk_error(err, keys):
    """Raise SetupError for a folder below WORK that cannot be listed."""
    raise SetupError(
        f"forceimport-live: cannot list {redact(str(err.filename), keys)}: {err.strerror}"
    )


def key_files(work, keys):
    """Return the regular files below work, dl left out; raise SetupError past KEY_SCAN_MAX_FILES."""
    found = []
    for top, dirs, files in os.walk(work, onerror=lambda err: walk_error(err, keys)):
        if top == work:
            dirs[:] = [d for d in dirs if d != "dl"]
        dirs.sort()
        for name in sorted(files):
            path = os.path.join(top, name)
            try:
                mode = os.lstat(path).st_mode
            except OSError as err:
                raise SetupError(
                    f"forceimport-live: cannot stat {redact(path, keys)}: {err.strerror}"
                ) from None
            if not stat.S_ISREG(mode):
                continue
            found.append(path)
            if len(found) > KEY_SCAN_MAX_FILES:
                raise SetupError(
                    f"forceimport-live: more than {KEY_SCAN_MAX_FILES} files below {redact(work, keys)}"
                )
    return found


def file_holds(path, needles, keys):
    """Report whether the file holds one of needles; blocks overlap by the longest needle minus one."""
    overlap = max(len(n) for n in needles) - 1
    tail = b""
    try:
        with open(path, "rb") as f:
            for _ in range(os.fstat(f.fileno()).st_size // KEY_SCAN_BLOCK + 2):
                block = f.read(KEY_SCAN_BLOCK)
                if not block:
                    return False
                window = tail + block
                if any(n in window for n in needles):
                    return True
                tail = window[-overlap:] if overlap else b""
    except OSError as err:
        raise SetupError(
            f"forceimport-live: cannot read {redact(path, keys)}: {err.strerror}"
        ) from None
    raise SetupError(f"forceimport-live: {redact(path, keys)} grew while it was read")


def check_keys(work, keys):
    """Raise SetupError naming the first file below work that holds an API key, never the key."""
    values = tuple(keys.values())
    needles = [key.encode() for key in values]
    for path in key_files(work, values):
        if file_holds(path, needles, values):
            raise SetupError(
                f"forceimport-live: {redact(os.path.relpath(path, work), values)} holds an *arr API key"
            )


def main():
    """Set up both apps, push the releases and write live.json and stalled.json into work.

    With --check-keys in place of PLANT, run only the API key check of work.
    """
    if len(sys.argv) != 3:
        raise SetupError(
            "usage: arr_setup.py WORK PLANT | arr_setup.py WORK --check-keys"
        )
    work, plant = sys.argv[1], sys.argv[2]
    if plant == "--check-keys":
        check_keys(work, read_keys())
        return
    state = read_state(work)
    keys = state["keys"]
    wait_ready(SONARR, keys["sonarr"])
    wait_ready(RADARR, keys["radarr"])
    setup_sonarr(keys["sonarr"], state["client_pass"])
    setup_radarr(keys["radarr"], state["client_pass"])
    push_releases(keys)
    wait_queues(state, plant)
    write_json(os.path.join(work, "live.json"), live_cases(state, plant))
    write_json(os.path.join(work, "stalled.json"), stalled_cases(state, plant))
    check_keys(work, keys)


if __name__ == "__main__":
    try:
        main()
    except SetupError as err:
        sys.exit(str(err))
