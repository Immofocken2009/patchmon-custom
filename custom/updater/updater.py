#!/usr/bin/env python3
"""PatchMon custom-image updater (runs on the Docker host, not in a container).

One button in PatchMon calls this service. It takes NO input from the caller:
what to do is computed here from the running image, the newest official
upstream release and the images that exist in GHCR. The only actions are
"report status" and "run the next step":

  full    newer upstream release  -> rebase the patch series, push branch+tag,
                                     wait for the GitHub Action, then deploy
  deploy  newer custom image only -> deploy it

Deploying = pg_dump backup, switch PATCHMON_SERVER_IMAGE in .env, pull, up -d,
wait until healthy, switch back if the new server never becomes healthy.

Security: bound to one address (the Docker network gateway), Bearer token,
constant-time compare, no shell, tags are validated against strict patterns.
"""
import hmac
import json
import os
import re
import subprocess
import sys
import threading
import time
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

CFG = {
    "repo_dir": os.environ.get("UPD_REPO_DIR", "/opt/patchmon-updater/repo"),
    "compose_dir": os.environ.get("UPD_COMPOSE_DIR", "/opt/patchmon"),
    "gh_repo": os.environ.get("UPD_GH_REPO", "Immofocken2009/patchmon-custom"),
    "image": os.environ.get("UPD_IMAGE", "ghcr.io/immofocken2009/patchmon-server"),
    "package": os.environ.get("UPD_PACKAGE", "patchmon-server"),
    "upstream_url": os.environ.get("UPD_UPSTREAM_URL", "https://github.com/PatchMon/PatchMon.git"),
    "state_file": os.environ.get("UPD_STATE_FILE", "/var/lib/patchmon-updater/state.json"),
    "token": os.environ.get("UPD_TOKEN", ""),
    "bind": os.environ.get("UPD_BIND", "127.0.0.1"),
    "port": int(os.environ.get("UPD_PORT", "8765")),
    "ci_timeout_s": int(os.environ.get("UPD_CI_TIMEOUT_S", "2400")),
    "health_timeout_s": int(os.environ.get("UPD_HEALTH_TIMEOUT_S", "420")),
}

STABLE_TAG = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
IMAGE_TAG = re.compile(r"^(\d+)\.(\d+)\.(\d+)-custom\.(\d+)$")
ENV_IMAGE_LINE = re.compile(r"^PATCHMON_SERVER_IMAGE=(.*)$", re.M)


# ---------------------------------------------------------------- pure logic
def parse_stable(tag):
    m = STABLE_TAG.match(tag or "")
    return tuple(int(x) for x in m.groups()) if m else None


def parse_image_tag(tag):
    """'2.1.8-custom.3' -> ((2,1,8), 3) or None."""
    m = IMAGE_TAG.match(tag or "")
    if not m:
        return None
    g = [int(x) for x in m.groups()]
    return (g[0], g[1], g[2]), g[3]


def newest_stable(tags):
    best = None
    for t in tags:
        v = parse_stable(t)
        if v and (best is None or v > best[0]):
            best = (v, t)
    return best[1] if best else None


def newest_image(image_tags):
    best = None
    for t in image_tags:
        p = parse_image_tag(t)
        if p and (best is None or p > best[0]):
            best = (p, t)
    return best[1] if best else None


def tag_to_base(tag):
    v = parse_stable(tag)
    return ".".join(map(str, v)) if v else None


def plan(running_image_tag, upstream_tags, ghcr_tags):
    """Decide the next step. Never goes backwards (golang-migrate refuses a
    binary older than the database)."""
    run = parse_image_tag(running_image_tag)
    newest_up = newest_stable(upstream_tags)
    newest_img = newest_image(ghcr_tags)
    out = {
        "running": running_image_tag,
        "upstream_latest": newest_up,
        "image_latest": newest_img,
        "action": "none",
        "target": None,
        "reason": "",
    }
    if run is None:
        out["action"], out["reason"] = "blocked", "Running image is not a custom image tag"
        return out
    run_base, _run_build = run
    up = parse_stable(newest_up) if newest_up else None
    img = parse_image_tag(newest_img) if newest_img else None

    if up and up > run_base:
        # A custom image for that release may already exist (earlier attempt).
        if img and img[0] == up:
            out.update(action="deploy", target=newest_img,
                       reason="Custom image for %s already built" % newest_up)
        else:
            out.update(action="full", target=newest_up,
                       reason="New upstream release %s" % newest_up)
        return out
    if img and img > run:
        if img[0] < run_base:
            out["reason"] = "Newest image is older than the running base"
            return out
        out.update(action="deploy", target=newest_img, reason="Newer custom build %s" % newest_img)
        return out
    out["reason"] = "Up to date"
    return out


# --------------------------------------------------------------- subprocesses
def run(cmd, cwd=None, check=True, timeout=900, env=None):
    p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=timeout, env=env)
    if check and p.returncode != 0:
        raise RuntimeError("%s failed (%d): %s" % (" ".join(cmd[:3]), p.returncode, (p.stderr or p.stdout).strip()[-600:]))
    return p


def upstream_tags():
    p = run(["git", "ls-remote", "--tags", "--refs", CFG["upstream_url"], "v*"], timeout=60)
    return [l.split("refs/tags/")[-1] for l in p.stdout.splitlines() if "refs/tags/" in l]


def ghcr_tags():
    p = run(["gh", "api", "--paginate", "/user/packages/container/%s/versions" % CFG["package"],
             "--jq", ".[].metadata.container.tags[]"], timeout=60)
    return [t for t in p.stdout.split() if parse_image_tag(t)]


def read_text(path):
    with open(path) as fh:
        return fh.read()


def write_text(path, text):
    with open(path, "w") as fh:
        fh.write(text)


def running_image_tag():
    txt = read_text(os.path.join(CFG["compose_dir"], ".env"))
    m = ENV_IMAGE_LINE.search(txt)
    if not m:
        return None
    ref = m.group(1).strip()
    return ref.rsplit(":", 1)[-1] if ":" in ref else None


# ------------------------------------------------------------------- git work
def ensure_repo():
    d = CFG["repo_dir"]
    if not os.path.isdir(os.path.join(d, ".git")):
        os.makedirs(os.path.dirname(d), exist_ok=True)
        run(["git", "clone", "-q", "https://github.com/%s.git" % CFG["gh_repo"], d], timeout=300)
    run(["git", "remote", "get-url", "upstream"], cwd=d, check=False)
    if run(["git", "remote", "get-url", "upstream"], cwd=d, check=False).returncode != 0:
        run(["git", "remote", "add", "upstream", CFG["upstream_url"]], cwd=d)
    run(["git", "fetch", "-q", "--tags", "--force", "upstream"], cwd=d, timeout=300)
    run(["git", "fetch", "-q", "--tags", "--force", "origin"], cwd=d, timeout=300)
    return d


class RebaseConflict(Exception):
    def __init__(self, files):
        super().__init__("Rebase conflict in: " + ", ".join(files))
        self.files = files


def rebase_series(repo, old_tag, new_tag, push=True, log=lambda m: None):
    """Rebase origin/custom/<old_tag> onto <new_tag>, create branch custom/<new_tag>
    and tag custom-<ver>-1; push both. Resumable: existing branch/tag are reused."""
    branch = "custom/" + new_tag
    ver = new_tag.lstrip("v")
    ctag = "custom-%s-1" % ver
    have_branch = run(["git", "rev-parse", "--verify", "-q", "refs/remotes/origin/" + branch], cwd=repo, check=False).returncode == 0
    if not have_branch:
        src = "refs/remotes/origin/custom/" + old_tag
        if run(["git", "rev-parse", "--verify", "-q", src], cwd=repo, check=False).returncode != 0:
            raise RuntimeError("branch custom/%s not found on origin" % old_tag)
        wt = os.path.join(repo, ".git", "upd-wt")
        run(["git", "worktree", "remove", "--force", wt], cwd=repo, check=False)
        run(["git", "branch", "-D", branch], cwd=repo, check=False)
        run(["git", "worktree", "add", "-q", "-b", branch, wt, src], cwd=repo)
        try:
            p = run(["git", "-c", "user.name=patchmon-updater", "-c", "user.email=updater@localhost",
                     "rebase", "--onto", new_tag, old_tag], cwd=wt, check=False, timeout=300)
            if p.returncode != 0:
                files = run(["git", "diff", "--name-only", "--diff-filter=U"], cwd=wt, check=False).stdout.split()
                run(["git", "rebase", "--abort"], cwd=wt, check=False)
                raise RebaseConflict(files or ["(unknown)"])
            log("rebased onto %s" % new_tag)
        finally:
            run(["git", "worktree", "remove", "--force", wt], cwd=repo, check=False)
        if push:
            run(["git", "push", "-q", "origin", branch], cwd=repo, timeout=300)
    else:
        log("branch %s already on origin, reusing" % branch)
        run(["git", "branch", "-f", branch, "refs/remotes/origin/" + branch], cwd=repo, check=False)

    have_tag = run(["git", "rev-parse", "--verify", "-q", "refs/tags/" + ctag], cwd=repo, check=False).returncode == 0
    remote_tag = run(["git", "ls-remote", "--tags", "origin", ctag], cwd=repo, check=False).stdout.strip() != ""
    if not remote_tag:
        if not have_tag:
            run(["git", "tag", ctag, branch], cwd=repo)
        if push:
            run(["git", "push", "-q", "origin", ctag], cwd=repo, timeout=300)
        log("pushed tag %s" % ctag)
    else:
        log("tag %s already on origin" % ctag)
    return branch, ctag


# ------------------------------------------------------------------ CI + deploy
def wait_for_ci(ctag, log):
    deadline = time.time() + CFG["ci_timeout_s"]
    seen = False
    while time.time() < deadline:
        p = run(["gh", "run", "list", "-R", CFG["gh_repo"], "--workflow", "custom-build.yml", "--branch", ctag,
                 "--json", "databaseId,status,conclusion,url", "-L", "1"], check=False, timeout=60)
        runs = json.loads(p.stdout or "[]") if p.returncode == 0 else []
        if runs:
            r = runs[0]
            if not seen:
                log("CI run started: %s" % r.get("url"))
                seen = True
            if r["status"] == "completed":
                if r["conclusion"] == "success":
                    log("CI finished successfully")
                    return
                raise RuntimeError("CI %s: %s" % (r["conclusion"], r.get("url")))
        time.sleep(20)
    raise RuntimeError("CI did not finish within %d minutes" % (CFG["ci_timeout_s"] // 60))


def set_env_image(tag):
    path = os.path.join(CFG["compose_dir"], ".env")
    txt = read_text(path)
    m = ENV_IMAGE_LINE.search(txt)
    if not m:
        raise RuntimeError("PATCHMON_SERVER_IMAGE not found in .env")
    new = "PATCHMON_SERVER_IMAGE=%s:%s" % (CFG["image"], tag)
    write_text(path, txt[:m.start()] + new + txt[m.end():])


def server_health():
    cid = run(["docker", "compose", "ps", "-q", "server"], cwd=CFG["compose_dir"], check=False).stdout.strip()
    if not cid:
        return "missing"
    return run(["docker", "inspect", "-f", "{{.State.Health.Status}}", cid], check=False).stdout.strip() or "unknown"


def wait_healthy(log):
    deadline = time.time() + CFG["health_timeout_s"]
    while time.time() < deadline:
        if server_health() == "healthy":
            return True
        time.sleep(5)
    return False


def deploy(tag, log):
    if not parse_image_tag(tag):
        raise RuntimeError("refusing invalid image tag")
    cd = CFG["compose_dir"]
    prev = running_image_tag()
    if prev and parse_image_tag(prev) and parse_image_tag(tag)[0] < parse_image_tag(prev)[0]:
        raise RuntimeError("refusing to go to an older upstream base (%s -> %s)" % (prev, tag))
    os.makedirs(os.path.join(cd, "backups"), exist_ok=True)
    backup = os.path.join(cd, "backups", "db-updater-%s.sql" % datetime.now().strftime("%Y%m%d-%H%M%S"))
    with open(backup, "wb") as fh:
        p = subprocess.run(["docker", "compose", "exec", "-T", "database", "sh", "-c",
                            'pg_dump -U "$POSTGRES_USER" "$POSTGRES_DB"'], cwd=cd, stdout=fh, stderr=subprocess.PIPE, timeout=900)
    if p.returncode != 0 or os.path.getsize(backup) < 1024:
        raise RuntimeError("database backup failed, nothing changed")
    log("backup written: %s" % backup)
    envbak = os.path.join(cd, "backups", ".env.updater-%s" % datetime.now().strftime("%Y%m%d-%H%M%S"))
    write_text(envbak, read_text(os.path.join(cd, ".env")))
    os.chmod(envbak, 0o600)
    set_env_image(tag)
    log("pulling %s" % tag)
    try:
        run(["docker", "compose", "pull", "server"], cwd=cd, timeout=900)
        run(["docker", "compose", "up", "-d", "server"], cwd=cd, timeout=300)
    except Exception:
        if prev:
            set_env_image(prev)
        raise
    log("waiting for the server to become healthy")
    if wait_healthy(log):
        log("server healthy on %s" % tag)
        return
    log("server did NOT become healthy, switching back to %s" % prev)
    if prev:
        set_env_image(prev)
        run(["docker", "compose", "up", "-d", "server"], cwd=cd, check=False, timeout=300)
        ok = wait_healthy(log)
        raise RuntimeError("new image unhealthy; rolled back to %s (%s). Backup: %s" % (prev, "healthy" if ok else "STILL UNHEALTHY", backup))
    raise RuntimeError("new image unhealthy and no previous image known. Backup: %s" % backup)


# ------------------------------------------------------------------------ job
class Job:
    def __init__(self):
        self.lock = threading.Lock()
        self.state = {"status": "idle", "step": "", "log": [], "started": None, "finished": None, "error": None, "target": None}
        self._load()

    def _load(self):
        try:
            with open(CFG["state_file"]) as fh:
                self.state = json.load(fh)
            if self.state.get("status") == "running":  # service restarted mid-job
                self.state["status"] = "interrupted"
        except Exception:
            pass

    def _save(self):
        try:
            os.makedirs(os.path.dirname(CFG["state_file"]), exist_ok=True)
            with open(CFG["state_file"], "w") as fh:
                json.dump(self.state, fh)
        except Exception:
            pass

    def log(self, msg):
        line = "%s %s" % (datetime.now(timezone.utc).strftime("%H:%M:%S"), msg)
        self.state["log"] = (self.state["log"] + [line])[-80:]
        self._save()

    def step(self, name):
        self.state["step"] = name
        self.log("== " + name)

    def start(self, p):
        if not self.lock.acquire(blocking=False):
            return False
        self.state = {"status": "running", "step": "start", "log": [], "started": time.time(), "finished": None, "error": None, "target": p["target"], "action": p["action"]}
        self._save()
        threading.Thread(target=self._run, args=(p,), daemon=True).start()
        return True

    def _run(self, p):
        try:
            tag = p["target"]
            if p["action"] == "full":
                self.step("Rebase patch series onto " + tag)
                repo = ensure_repo()
                old = "v" + ".".join(map(str, parse_image_tag(p["running"])[0]))
                _branch, ctag = rebase_series(repo, old, tag, log=self.log)
                self.step("Wait for GitHub Action (tests + image build)")
                wait_for_ci(ctag, self.log)
                tag = "%s-custom.1" % tag.lstrip("v")
            self.step("Deploy " + tag)
            deploy(tag, self.log)
            self.state["status"] = "success"
            self.step("done")
        except RebaseConflict as e:
            self.state["status"], self.state["error"] = "failed", "%s. Nothing was pushed; resolve by hand (see custom/UPGRADE.md)." % e
        except Exception as e:  # noqa: BLE001
            self.state["status"], self.state["error"] = "failed", str(e)
        finally:
            self.state["finished"] = time.time()
            self.log("finished: %s" % self.state["status"])
            self.lock.release()


JOB = Job()
_status_cache = {"t": 0, "v": None}


def status():
    now = time.time()
    if _status_cache["v"] is None or now - _status_cache["t"] > 60:
        try:
            p = plan(running_image_tag(), upstream_tags(), ghcr_tags())
        except Exception as e:  # noqa: BLE001
            p = {"action": "blocked", "reason": "Could not check: %s" % e, "running": None, "target": None}
        _status_cache.update(t=now, v=p)
    return {"plan": _status_cache["v"], "job": JOB.state}


# ------------------------------------------------------------------------ http
class Handler(BaseHTTPRequestHandler):
    server_version = "pm-updater"

    def log_message(self, *a):
        pass

    def _auth(self):
        got = self.headers.get("Authorization", "")
        want = "Bearer " + CFG["token"]
        return bool(CFG["token"]) and hmac.compare_digest(got.encode(), want.encode())

    def _send(self, code, obj):
        b = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self):
        if not self._auth():
            return self._send(401, {"error": "unauthorized"})
        if self.path == "/status":
            return self._send(200, status())
        self._send(404, {"error": "not found"})

    def do_POST(self):
        if not self._auth():
            return self._send(401, {"error": "unauthorized"})
        if self.path == "/run":
            _status_cache["v"] = None
            p = status()["plan"]
            if p["action"] not in ("full", "deploy"):
                return self._send(409, {"error": p.get("reason") or "nothing to do"})
            if not JOB.start(p):
                return self._send(409, {"error": "an update is already running"})
            return self._send(202, {"started": True, "plan": p})
        if self.path == "/refresh":
            _status_cache["v"] = None
            return self._send(200, status())
        self._send(404, {"error": "not found"})


def main():
    if len(CFG["token"]) < 32:
        sys.exit("UPD_TOKEN must be set (at least 32 characters)")
    ThreadingHTTPServer((CFG["bind"], CFG["port"]), Handler).serve_forever()


if __name__ == "__main__":
    main()
