#!/usr/bin/env python3
"""Operate only the existing, single-node 43chat PRO Compose project."""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile


ROOT = Path("/opt/43chat-online")
STACK = ROOT / "prepare-r7"
ENVFILE = STACK / "online-release.env"
CONFIG = ROOT / "im/config.yml"
COMPOSE = "/usr/local/bin/docker-compose"
FILES = [STACK / "compose.yml", STACK / "compose.mindlink.yml"]
PROJECT = "im-server-online"
SERVICE = "im-server"
CONTAINER = PROJECT + "-" + SERVICE + "-1"
BASE = "sha256:2f76f5bd06a8ae6914966516f7585e2905ab7cc8d372584d477b1d7cc92c64fb"
REVISION = "org.opencontainers.image.revision"
BINARY = "43chat.binary.sha256"
PROBE = "43chat.schema-check.sha256"
DIGEST = r"sha256:[a-f0-9]{64}"
PIN = re.compile(rb"(?m)^IM_SERVER_IMAGE=(sha256:[0-9a-f]{64})(?=\r?$)")
PORTS = (9001, 9002, 9003, 18090)
MOUNTS = {
    "/opt/conf/config.yml": ("config.yml", False),
    "/opt/kvdb_data": ("kvdb_data", True),
    "/opt/uploads": ("uploads", True),
    "/opt/mindlink-authority": ("mindlink-authority", False),
    "/run/43chat-online/authority.json": ("authority.json", False),
    "/run/43chat-online/authority.dsn": ("authority.dsn", False),
}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def run(*args, env=None, timeout=40, pass_fds=()):
    # Do not forward Compose interpolation errors, inspect data or private config.
    result = subprocess.run(args, env=env or {"PATH": os.defpath + ":/usr/sbin:/usr/local/bin"},
                            capture_output=True, text=True, timeout=timeout, pass_fds=pass_fds)
    if result.returncode:
        raise RuntimeError(f"{Path(args[0]).name} {args[1]} failed (exit {result.returncode})")
    return result.stdout.strip()


def docker(*args, **kwargs):
    return run("docker", *args, **kwargs)


def compose(*args, image=None, **kwargs):
    env = {"PATH": os.defpath + ":/usr/sbin:/usr/local/bin"}
    if image:
        env["IM_SERVER_IMAGE"] = image
    return run(COMPOSE, "-p", PROJECT, "--env-file", str(ENVFILE),
               "-f", str(FILES[0]), "-f", str(FILES[1]), *args, env=env, **kwargs)


def check_schema(actual, expected):
    require(actual == expected and actual and re.fullmatch("[0-9]{8}", actual),
            f"IM schema does not match expected version {expected}")


def repin(content, old, new):
    require(re.fullmatch(DIGEST, new) and PIN.findall(content) == [old.encode()] and
            len(re.findall(rb"(?m)^\s*(?:export\s+)?IM_SERVER_IMAGE\s*=", content)) == 1,
            "online-release.env must pin just the active image")
    return PIN.sub(b"IM_SERVER_IMAGE=" + new.encode(), content)


def atomic_write(path, data):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        staged = Path(tmp.name)
        try:
            tmp.write(data)
            tmp.flush()
            os.fsync(tmp.fileno())
            tmp.close()
            os.replace(staged, path)
        finally:
            staged.unlink(missing_ok=True)


def install_pin(path, original, old, new):
    updated = repin(original, old, new)
    require(path.read_bytes() == original, "release configuration changed during deployment")
    atomic_write(path.with_suffix(".env.previous"), original)
    atomic_write(path, updated)


def validate_mounts(current):
    binds = {m["Destination"]: (m["Source"], m["RW"]) for m in current["Mounts"] if m["Type"] == "bind"}
    expected = {dest: (str(ROOT / "im" / name), writable) for dest, (name, writable) in MOUNTS.items()}
    require(binds == expected, "unexpected PRO configuration, authority or data mount")
    for path, writable in binds.values():
        p = Path(path)
        require(p.resolve(strict=True) == p and (p.is_dir() if writable else p.is_file()),
                "invalid PRO mount source")
    require(any(m["Destination"] == "/opt/logs" and m.get("Name") == PROJECT + "_im-logs"
                and m["RW"] for m in current["Mounts"]), "unexpected IM log volume")


def health():
    for port, path in [(9002, "/health"), (18090, "/login")]:
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
        try:
            conn.request("GET", path)
            response = conn.getresponse()
            require(response.status == 200, f"PRO port {port} {path} failed")
            body = response.read(16384)
            require(json.loads(body).get("status") == "ok" if port == 9002 else b"<html" in body.lower(),
                    f"unexpected PRO response on {port}")
        finally:
            conn.close()


def render(image=None):
    config = json.loads(compose("config", "--format", "json", image=image))
    require(config["name"] == PROJECT and set(config["services"]) == {SERVICE}, "unexpected PRO project")
    service = config["services"][SERVICE]
    require(service["entrypoint"] == ["/opt/imserver"] and service["pull_policy"] == "never"
            and service["healthcheck"]["test"][-1] == "http://127.0.0.1:9002/health",
            "unexpected PRO entry point or healthcheck")
    return config


def inspect_active():
    for p in [ROOT, STACK, ENVFILE, *FILES]:
        require(p.resolve(strict=True) == p and p.stat().st_uid == 0 and not p.stat().st_mode & 0o022,
                "unexpected PRO release file ownership or path")
    current = json.loads(docker("inspect", "--type", "container", CONTAINER))[0]
    labels = current["Config"]["Labels"]
    for key, value in {"project": PROJECT, "service": SERVICE, "project.working_dir": str(STACK),
                       "project.config_files": ",".join(map(str, FILES)),
                       "project.environment_file": str(ENVFILE)}.items():
        require(labels["com.docker.compose." + key] == value, "unexpected PRO Compose " + key)
    require(current["State"]["Running"] and current["State"]["Health"]["Status"] == "healthy",
            "active IM is not healthy; inspect before changing it")
    image, revision = current["Image"], labels[REVISION]
    require(re.fullmatch(DIGEST, image) and re.fullmatch("[a-f0-9]{40}", revision),
            "missing PRO image identity")
    repin(ENVFILE.read_bytes(), image, image)
    require(render()["services"][SERVICE]["image"] == image, "active image differs from PRO release file")
    require(compose("config", "--hash", SERVICE).split() == [SERVICE, labels["com.docker.compose.config-hash"]],
            "active PRO Compose configuration has drifted")
    require(current["NetworkSettings"]["Ports"] == {
        f"{port}/tcp": [{"HostIp": "127.0.0.1", "HostPort": str(port)}] for port in PORTS
    }, "unexpected PRO port mapping")
    validate_mounts(current)
    cid = current["Id"]
    require(docker("exec", cid, "sha256sum", "/opt/imserver").split()[0] == labels[BINARY],
            "running IM binary differs from its image label")
    health()
    schema = None
    if PROBE in labels:
        require(docker("exec", cid, "sha256sum", "/opt/im-schema-check").split()[0] == labels[PROBE],
                "schema reader differs from its image label")
        schema = docker("exec", cid, "/opt/im-schema-check")
        require(re.fullmatch("[0-9]{8}", schema), "invalid live schema")
    return cid, revision, image, schema


def runtime_base():
    require(docker("image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}",
                   BASE) == BASE + " linux/amd64", "pinned PRO runtime base unavailable")
    return BASE


def tag(revision):
    return "43chat-im-online:" + revision


def find_image(revision):
    ids = docker("image", "ls", "--no-trunc", "--format", "{{.ID}}", tag(revision)).splitlines()
    if not ids:
        return None
    require(len(ids) == 1 and re.fullmatch(DIGEST, ids[0]), "ambiguous PRO candidate image")
    data = json.loads(docker("image", "inspect", ids[0]))[0]
    labels = data["Config"]["Labels"]
    require(data["Os"] == "linux" and data["Architecture"] == "amd64" and labels[REVISION] == revision
            and labels["io.43chat.release"] == revision and labels["org.opencontainers.image.base.digest"] == BASE
            and all(re.fullmatch("[a-f0-9]{64}", labels[k]) for k in [BINARY, PROBE]),
            "candidate PRO image metadata mismatch")
    return ids[0]


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def unpack(archive, checksum, dest):
    expected = {"imserver", "im-schema-check"}
    with archive.open("rb") as raw:
        require(hashlib.file_digest(raw, "sha256").hexdigest() == checksum, "upload checksum mismatch")
        raw.seek(0)
        with tarfile.open(fileobj=raw, mode="r:gz") as tar:
            items = tar.getmembers()
            require(len(items) == 2 and {m.name for m in items} == expected and
                    all(m.isfile() and 0 < m.size <= 256 * 1024 * 1024 for m in items), "invalid PRO bundle")
            for member in items:
                target = dest / member.name
                with target.open("xb") as output:
                    shutil.copyfileobj(tar.extractfile(member), output)
                target.chmod(0o755)


def build(args, lock):
    archive = Path(args.archive)
    require(archive.parent == Path("/tmp") and not archive.is_symlink() and archive.is_file() and
            re.fullmatch(rf"43chat-im-pro-{args.release}-[a-f0-9]{{32}}\.tar\.gz", archive.name),
            "unexpected PRO archive path")
    with tempfile.TemporaryDirectory(dir=ROOT, prefix=".im-build-") as tmp:
        folder = Path(tmp)
        copied = folder / "upload"
        shutil.copyfile(archive, copied)
        payload = folder / "context"
        payload.mkdir()
        unpack(copied, args.sha256, payload)
        base = runtime_base()
        (payload / "Dockerfile").write_text(
            f"FROM {base}\nCOPY imserver im-schema-check /opt/\n", encoding="ascii")
        binary = digest(payload / "imserver")
        probe = digest(payload / "im-schema-check")
        print("Building verified PRO image for " + args.release, flush=True)
        docker("build", "--network=none", "--pull=false", "--iidfile", str(folder / "image-id"),
               "--label", f"{REVISION}={args.release}", "--label", f"io.43chat.release={args.release}",
               "--label", f"org.opencontainers.image.base.digest={base}",
               "--label", f"{BINARY}={binary}", "--label", f"{PROBE}={probe}",
               "-t", tag(args.release), str(payload), env={"PATH": os.defpath, "DOCKER_BUILDKIT": "0"},
               pass_fds=(lock,), timeout=300)
        image = find_image(args.release)
        require(image and (folder / "image-id").read_text().strip() == image, "unexpected built image")
        return image


def candidate_schema(image, current):
    labels = json.loads(docker("image", "inspect", image))[0]["Config"]["Labels"]
    hashes = docker("run", "--rm", "--network=none", "--read-only", "--entrypoint", "sha256sum",
                    image, "/opt/imserver", "/opt/im-schema-check").splitlines()
    require([line.split()[0] for line in hashes] == [labels[BINARY], labels[PROBE]],
            "candidate binaries differ from their image labels")
    return docker("run", "--rm", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                  "--network=container:" + current, "--mount", f"type=bind,src={CONFIG},dst=/opt/conf/config.yml,readonly",
                  "--entrypoint", "/opt/im-schema-check", image)


def apply(args, lock, current, target):
    cid, revision, old, schema = current
    original = ENVFILE.read_bytes()
    before = render()
    before["services"][SERVICE]["image"] = target
    require(render(target) == before, "candidate changes more than the IM image")
    if old != target:
        check_schema(candidate_schema(target, cid), args.from_schema)
    require(inspect_active() == current, "active PRO deployment changed during preparation")
    if old != target:
        install_pin(ENVFILE, original, old, target)
        try:
            require(render() == before, "effective PRO configuration changed before replacement")
        except BaseException:
            # Compose has not been asked to touch the container yet.
            if ENVFILE.read_bytes() == repin(original, old, target):
                atomic_write(ENVFILE, original)
            raise
    print(f"PRO replacing {revision} {old} with {args.release} {target}", flush=True)
    try:
        compose("up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate",
                "--wait", "--wait-timeout", "210", SERVICE, timeout=260, pass_fds=(lock,))
        new_id, running, actual, database = inspect_active()
        require(new_id != cid and actual == target and running == args.release,
                "PRO replacement identity mismatch")
        if old != target or schema is not None:
            check_schema(database, args.to_schema)
        print(f"PRO healthy: {running} {actual} container {new_id[:12]} schema {database or 'unverified'}")
    except BaseException:
        print("PRO switch incomplete. Inspect the actual container, database and writes before recovery. "
              "No automatic image or database rollback.", file=sys.stderr)
        if old != target:
            print(f"Previous environment: {ENVFILE}.previous, previous image: {old}", file=sys.stderr)
        raise


def execute(args, lock=None):
    current = inspect_active()
    cid, running, old, database = current
    if args.deploy:
        require(args.expected_id == cid, "active container changed since preflight")
        if database is not None:
            check_schema(database, args.from_schema)
        require(args.to_schema >= args.from_schema, "PRO schema downgrade refused")
        require(not args.current or running == args.release, "wrong current image")
    revision = args.release or running
    image = old if revision == running else find_image(revision)
    if image is None:
        runtime_base()
    if args.check:
        return dict(id=cid, running=running, active_image=old, database=database, image=image)
    if image == old and not args.current:
        print("PRO is already running the requested revision. No restart.")
        return
    if not image:
        require(args.archive and args.sha256, "missing candidate bundle")
        image = build(args, lock)
    apply(args, lock, current, image)


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--deploy", action="store_true")
    parser.add_argument("--release")
    parser.add_argument("--current", action="store_true")
    parser.add_argument("--expected-id")
    parser.add_argument("--from-schema")
    parser.add_argument("--to-schema")
    parser.add_argument("--archive")
    parser.add_argument("--sha256")
    args = parser.parse_args(argv)
    if args.deploy or args.release:
        require(re.fullmatch("[a-f0-9]{40}", args.release or ""), "invalid PRO revision")
    if args.deploy:
        require(re.fullmatch("[a-f0-9]{64}", args.expected_id or "") and
                all(re.fullmatch("[0-9]{8}", s or "") for s in (args.from_schema, args.to_schema)),
                "invalid PRO deployment preconditions")
    return args


def main():
    import fcntl
    args = parse_args()
    require(os.geteuid() == 0 and socket.gethostname().split(".")[0] == "english-sentry",
            "not the selected PRO IM host")
    lock = os.open(ROOT, os.O_DIRECTORY | os.O_RDONLY | os.O_NOFOLLOW)
    try:
        fcntl.flock(lock, (fcntl.LOCK_SH if args.check else fcntl.LOCK_EX) | fcntl.LOCK_NB)
        result = execute(args, lock)
        if args.check:
            print(json.dumps(result))
    finally:
        os.close(lock)


if __name__ == "__main__":
    try:
        main()
    except BlockingIOError:
        sys.exit("PRO deployment already in progress")
    except (RuntimeError, ValueError) as error:
        sys.exit("PRO stopped: " + str(error))
    except (OSError, KeyError, TypeError, IndexError, tarfile.TarError,
            subprocess.SubprocessError, http.client.HTTPException) as error:
        sys.exit("PRO stopped: " + type(error).__name__)
