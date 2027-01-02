"""Counts the visitors of every website on this server, per day.

Reads what Caddy logged, adds it to the counts and empties the log, so IP
addresses are on disk for seconds only. A visitor is a salted hash of address
and browser, and the salt is thrown away at the end of the day: nobody can be
followed from one day to the next, or found again. The API reads report.json.
"""

import hashlib
import json
import os
import re
import secrets
import signal
import sys
import time
from array import array
from glob import glob

LOGS, STATE = sys.argv[1:3]
READ_EVERY = 10
SAVE_EVERY = 60
KEEP_DAYS = 8  # what the API may still have to fetch after an outage
MAX_VISITORS = 500_000  # per day on the whole server, about 50 MB of memory
DAY = 86_400
WIB = 7 * 3600

# CUBOT is a brand of phones.
BOT = re.compile(r"(?<!cu)bot|crawl|spider|slurp|scan|monitor|headless|lighthouse|python|curl|wget", re.I)


def first(headers, name):
    values = (headers or {}).get(name) or [""]
    return values[0]


def page_view(entry):
    """Returns site, time, address and browser, or None for anything but a person opening a page."""
    logger = entry.get("logger", "")
    request = entry["request"]
    asked = request.get("headers")
    browser = first(asked, "User-Agent")
    if not logger.startswith("http.log.access.site-") or request.get("method") != "GET":
        return None
    if not browser.startswith(("Mozilla/", "Opera/")) or BOT.search(browser):
        return None
    if "prefetch" in first(asked, "Sec-Purpose") + first(asked, "Purpose"):
        return None
    status = entry["status"]
    kind = first(entry.get("resp_headers"), "Content-Type")
    # A page that did not change is answered without a type.
    if not (200 <= status < 300 and kind.startswith("text/html") or status == 304 and "text/html" in first(asked, "Accept")):
        return None
    # Set by Cloudflare when a client put their own domain behind it.
    # X-Hc-Visitor comes from the server that a website moved away from.
    address = first(asked, "Cf-Connecting-Ip") or first(asked, "X-Hc-Visitor") or request["remote_ip"]
    return logger.rpartition("-")[2], entry["ts"], address, browser


class Counter:
    def __init__(self):
        self.day = 0
        self.salt = b""
        self.seen = set()
        self.days = {}  # start of the day in ms, to site, to [visitors, page views]
        try:
            with open(STATE + "/state.json") as f:
                saved = json.load(f)
            self.day, self.salt, self.days = saved["day"], bytes.fromhex(saved["salt"]), saved["days"]
            hashes = array("Q")
            with open(STATE + "/seen", "rb") as f:
                hashes.frombytes(f.read())
            self.seen = set(hashes)
        except FileNotFoundError:
            pass
        except (ValueError, KeyError) as error:
            print("starting again, the saved state is damaged:", error, flush=True)

    def add(self, site, at, address, browser):
        day = int(at + WIB) // DAY
        if day > self.day:
            self.day, self.salt, self.seen = day, secrets.token_bytes(16), set()
            oldest = self.start(day - KEEP_DAYS + 1)
            self.days = {d: sites for d, sites in self.days.items() if int(d) >= oldest}
        # Requests that ended around midnight count for the new day.
        counts = self.days.setdefault(str(self.start(self.day)), {}).setdefault(site, [0, 0])
        counts[1] += 1
        text = "\n".join((site, address, browser)).encode(errors="replace")
        visitor = int.from_bytes(hashlib.blake2b(text, digest_size=8, key=self.salt).digest())
        if visitor not in self.seen and len(self.seen) < MAX_VISITORS:
            self.seen.add(visitor)
            counts[0] += 1

    @staticmethod
    def start(day):
        return (day * DAY - WIB) * 1000

    def read(self):
        """Counts and removes everything logged so far."""
        live = LOGS + "/access.log"
        for path in sorted(glob(LOGS + "/access-*.log")) + [live]:
            try:
                f = open(path, "r+b")
            except FileNotFoundError:
                continue
            with f:
                for line in f:
                    try:
                        view = page_view(json.loads(line))
                    except (ValueError, KeyError, TypeError, AttributeError):
                        continue
                    if view:
                        self.add(*view)
                f.truncate(0)
            if path != live:
                os.remove(path)

    def save(self):
        write("seen", array("Q", self.seen).tobytes())
        write("state.json", json.dumps({"day": self.day, "salt": self.salt.hex(), "days": self.days}).encode())

    def report(self):
        write("report.json", json.dumps(self.days).encode())


def write(name, data):
    path = STATE + "/" + name
    with open(path + ".new", "wb") as f:
        f.write(data)
    os.replace(path + ".new", path)


def main():
    signal.signal(signal.SIGTERM, lambda *_: sys.exit())
    counter = Counter()
    saved = time.monotonic()
    try:
        while True:
            counter.read()
            counter.report()
            if time.monotonic() - saved >= SAVE_EVERY:
                counter.save()
                saved = time.monotonic()
            time.sleep(READ_EVERY)
    finally:
        counter.save()


main()
