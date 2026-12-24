# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Check what TestLiveStalledRemoval left behind on the real apps of forceimport_live.sh.

    python3 -I verify_removal.py WORK

The *arr API keys come from the environment (SNATCHARR_LIVE_KEY_SONARR, SNATCHARR_LIVE_KEY_RADARR).
For each case of WORK/stalled.json, the download client (qBittorrent, or Transmission when
SNATCHARR_FORCEIMPORT_CLIENT says so) no longer holds the torrent and the *arr blocklist holds
the release. Transmission is asked over its RPC (torrent-get by hashString, after the session
id handshake). The plant held (Transmission only) adds the removed torrent back first, so the
check must refuse. Prints one ok line per check; exits non-zero on the first miss.
"""

import base64
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

QBIT = f"http://127.0.0.1:{os.environ.get('QBITTORRENT_PORT', '18203')}"
TRANSMISSION = (
    f"http://127.0.0.1:{os.environ.get('TRANSMISSION_PORT', '18204')}/transmission/rpc"
)
CLIENT = os.environ.get("SNATCHARR_FORCEIMPORT_CLIENT", "qbittorrent")
PLANT = os.environ.get("SNATCHARR_FORCEIMPORT_PLANT", "")


class CheckError(Exception):
    """A check failed; the __main__ entry point prints it and exits non-zero."""


def open_http(req, timeout):
    """Open req after checking that its URL scheme is http or https; raise CheckError otherwise."""
    raw_url = req.full_url if isinstance(req, urllib.request.Request) else str(req)
    scheme = urllib.parse.urlsplit(raw_url).scheme.lower()
    if scheme not in ("http", "https"):
        raise CheckError(f"refusing non-http URL scheme {scheme!r}: {raw_url}")
    return urllib.request.urlopen(req, timeout=timeout)  # nosec B310  # the scheme check above allows only http and https


def get(url, headers):
    """GET url with headers and return the body bytes; raise CheckError on a network error."""
    req = urllib.request.Request(url, headers=headers)
    try:
        with open_http(req, 30) as resp:
            return resp.read()
    except (urllib.error.URLError, OSError) as err:
        raise CheckError(f"forceimport-live: GET {url}: {err}")


def qbit_cookie(password):
    """Log in to qBittorrent and return its session cookie; raise CheckError without one."""
    data = urllib.parse.urlencode({"username": "admin", "password": password}).encode()
    req = urllib.request.Request(
        QBIT + "/api/v2/auth/login", data=data, headers={"Referer": QBIT}
    )
    try:
        with open_http(req, 30) as resp:
            cookie = resp.headers.get("Set-Cookie", "").split(";")[0]
    except (urllib.error.URLError, OSError) as err:
        raise CheckError(f"forceimport-live: qBittorrent login: {err}")
    if not cookie:
        raise CheckError("forceimport-live: qBittorrent login returned no session")
    return cookie


def transmission_rpc(auth, session, method, arguments):
    """Call one Transmission RPC method and return its arguments; raise CheckError on a failure.

    Transmission answers HTTP 409 with X-Transmission-Session-Id first; the call repeats
    once with that id.
    """
    body = json.dumps({"method": method, "arguments": arguments}).encode()
    for _ in range(2):
        headers = {"Authorization": auth, "X-Transmission-Session-Id": session}
        req = urllib.request.Request(TRANSMISSION, data=body, headers=headers)
        try:
            with open_http(req, 30) as resp:
                out = json.loads(resp.read())
        except urllib.error.HTTPError as err:
            if err.code != 409:
                raise CheckError(
                    f"forceimport-live: Transmission {method}: HTTP {err.code}"
                )
            session = err.headers.get("X-Transmission-Session-Id", "")
            continue
        except (urllib.error.URLError, OSError) as err:
            raise CheckError(f"forceimport-live: Transmission {method}: {err}")
        if out.get("result") != "success":
            raise CheckError(
                f"forceimport-live: Transmission {method}: {out.get('result')}"
            )
        return out.get("arguments", {})
    raise CheckError(f"forceimport-live: Transmission {method}: no session id accepted")


def transmission_auth(password):
    """Return the Basic authorization header of the harness's Transmission login."""
    return "Basic " + base64.b64encode(f"snatch:{password}".encode()).decode()


def check_transmission_gone(auth, case):
    """Require that Transmission no longer holds the case's torrent; raise CheckError after the bound."""
    if PLANT == "held":
        # The planted defect: the torrent is back in the client when the check looks.
        path = f"/downloads/torrents/{case['kind']}-stalled.torrent"
        transmission_rpc(auth, "", "torrent-add", {"filename": path})
    for _ in range(15):
        args = {"ids": [case["download_id"]], "fields": ["hashString"]}
        if not transmission_rpc(auth, "", "torrent-get", args).get("torrents"):
            print(f"ok   Transmission dropped the stalled {case['kind']} torrent")
            return
        time.sleep(2)
    raise CheckError(
        f"forceimport-live: Transmission still holds the stalled {case['kind']} torrent {case['download_id']}"
    )


def check_qbit_gone(cookie, case):
    """Require that qBittorrent no longer holds the case's torrent; raise CheckError after the bound."""
    url = f"{QBIT}/api/v2/torrents/info?hashes={case['download_id']}"
    for _ in range(15):
        held = json.loads(get(url, {"Cookie": cookie, "Referer": QBIT}))
        if not held:
            print(f"ok   qBittorrent dropped the stalled {case['kind']} torrent")
            return
        time.sleep(2)
    raise CheckError(
        f"forceimport-live: qBittorrent still holds the stalled {case['kind']} torrent {case['download_id']}"
    )


def arr_key(kind):
    """Return the API key of kind from the environment; raise CheckError when it is not set."""
    name = f"SNATCHARR_LIVE_KEY_{kind.upper()}"
    key = os.environ.get(name, "")
    if not key:
        raise CheckError(f"forceimport-live: {name} is not set")
    return key


def check_blocklisted(case):
    """Require that the *arr blocklist holds the case's release; raise CheckError otherwise."""
    body = get(
        f"{case['url']}/api/v3/blocklist?pageSize=100",
        {"X-Api-Key": arr_key(case["kind"])},
    )
    for rec in json.loads(body).get("records", []):
        held = (rec.get("torrentInfoHash") or "").lower() == case["download_id"]
        if held or rec.get("sourceTitle") == case["title"]:
            print(
                f"ok   {case['kind']} blocklisted the stalled release {case['title']}"
            )
            return
    raise CheckError(
        f"forceimport-live: stalled {case['kind']} release {case['title']} is not on the blocklist"
    )


def main():
    """Check every case of work/stalled.json: torrent dropped by the client and release blocklisted."""
    work = sys.argv[1]
    with open(os.path.join(work, "client.pass"), encoding="utf-8") as f:
        password = f.read().strip()
    credential = (
        transmission_auth(password)
        if CLIENT == "transmission"
        else qbit_cookie(password)
    )
    with open(os.path.join(work, "stalled.json"), encoding="utf-8") as f:
        cases = json.load(f)
    for case in cases:
        if CLIENT == "transmission":
            check_transmission_gone(credential, case)
        else:
            check_qbit_gone(credential, case)
        check_blocklisted(case)


if __name__ == "__main__":
    try:
        main()
    except CheckError as err:
        sys.exit(str(err))
