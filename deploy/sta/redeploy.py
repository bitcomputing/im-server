#!/usr/bin/env python3
"""Check or deploy a prepared STA or PRE IM release on its Linux host."""

import argparse
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import tempfile
import time


SERVICE = "im-server"
PRE_LOCK = Path("/run/lock/43chat-im-pre-deploy.lock")
PRE_NGINX_SITE = Path("/etc/nginx/conf.d/43chat-im-pre.conf")
PRE_NGINX_MARKER = b"# Managed by deploy/pre/deploy.sh for 43chat pre."
RELEASE_ENV_KEYS = {
    "IM_SERVER_IMAGE", "IM_CONFIG_FILE", "IM_DB_HOST", "IM_DB_PORT",
    "MINDLINK_AUTHORITY_PROGRAM", "MINDLINK_AUTHORITY_CONFIG", "MINDLINK_AUTHORITY_DSN",
}


def inspect_container(project):
    output = subprocess.check_output(
        ["docker", "inspect", "--type", "container", project + "-im-server-1"], text=True,
    )
    container = json.loads(output)[0]
    labels = container["Config"].get("Labels") or {}
    if labels.get("com.docker.compose.project") != project or labels.get("com.docker.compose.service") != SERVICE:
        raise RuntimeError("container belongs to an unexpected Compose project or service")
    return container


def active_layout(root, environment, current):
    labels = current["Config"]["Labels"]
    files = [Path(value) for value in labels["com.docker.compose.project.config_files"].split(",")]
    release = files[0].parents[2]
    stack = release / "deploy" / environment
    if release.parent != root / "releases" or not re.fullmatch(r"[0-9a-f]{40}", release.name):
        raise RuntimeError("active Compose files are outside the expected releases directory")
    if files not in ([stack / "compose.yml"], [stack / "compose.yml", stack / "compose.mindlink.yml"]):
        raise RuntimeError("active Compose files do not belong to the expected IM release")
    envfile = Path(labels["com.docker.compose.project.environment_file"])
    if envfile not in (release / f"{environment}-release.env", stack / ".env"):
        raise RuntimeError("active Compose environment file is outside the expected IM release")
    return release, files, envfile


def check_database(root, helper):
    subprocess.run(["python3", "-B", str(helper), "check", "--config", str(root / "secrets" / "config.yml")],
                   check=True)


def check_sta_target_config(root, helper):
    # The target helper validates credentials and settings without expecting its schema to exist yet.
    loader = "import runpy, sys; runpy.run_path(sys.argv[1])['load_config'](sys.argv[2])"
    try:
        subprocess.run(["python3", "-B", "-c", loader, str(helper), str(root / "secrets" / "config.yml")],
                       check=True, capture_output=True)
    except subprocess.CalledProcessError as error:
        raise RuntimeError("target STA database checker cannot read the current configuration") from error


def pre_nginx_config(template):
    candidate = template.read_bytes().replace(b"\r\n", b"\n")
    if not candidate.startswith(PRE_NGINX_MARKER + b"\n"):
        raise RuntimeError("PRE Nginx template has an unexpected ownership marker")
    if PRE_NGINX_SITE.is_symlink() or (PRE_NGINX_SITE.exists() and not PRE_NGINX_SITE.is_file()):
        raise RuntimeError(f"Unmanaged Nginx site: {PRE_NGINX_SITE}")
    previous = PRE_NGINX_SITE.read_bytes() if PRE_NGINX_SITE.exists() else None
    if previous is not None and previous.splitlines()[:1] != [PRE_NGINX_MARKER]:
        raise RuntimeError(f"Unmanaged Nginx site: {PRE_NGINX_SITE}")
    return candidate, previous


def nginx_test():
    result = subprocess.run(["nginx", "-t"], capture_output=True, text=True)
    if result.returncode or re.search(r'conflicting server name "(?:im-pre|wsim-pre)\.43chat\.cn"', result.stderr):
        raise RuntimeError("PRE Nginx configuration check failed: " + result.stderr.strip())


def pre_health(url, *extra_args):
    result = subprocess.run(
        ["curl", "--noproxy", "*", "-sS", "--max-time", "4", "-o", "/dev/null", "-w", "%{http_code}",
         *extra_args, url], capture_output=True, text=True,
    )
    return result.returncode == 0 and result.stdout == "200"


def apply_pre_nginx(candidate, previous):
    if not pre_health("http://127.0.0.1:19103/health"):
        raise RuntimeError("PRE IM origin did not return HTTP 200")
    with tempfile.TemporaryDirectory(prefix=".43chat-im-pre.", dir=PRE_NGINX_SITE.parent) as tmp:
        directory = Path(tmp)
        backup = directory / "previous"
        changed = candidate != previous
        success = False
        installed = False
        try:
            if changed:
                if previous is not None:
                    shutil.copy2(PRE_NGINX_SITE, backup)
                replacement = directory / "new"
                replacement.write_bytes(candidate)
                replacement.chmod(0o644)
                installed = True
                os.replace(replacement, PRE_NGINX_SITE)
            nginx_test()
            subprocess.run(["systemctl", "reload", "nginx"], check=True)
            for _ in range(10):
                if pre_health("http://127.0.0.1/health", "-H", "Host: wsim-pre.43chat.cn"):
                    success = True
                    return
                time.sleep(1)
            raise RuntimeError("PRE Nginx origin route did not return HTTP 200")
        finally:
            if installed and not success:
                if previous is None:
                    PRE_NGINX_SITE.unlink(missing_ok=True)
                else:
                    os.replace(backup, PRE_NGINX_SITE)
                nginx_test()
                subprocess.run(["systemctl", "reload", "nginx"], check=True)


def redeploy(root, check_only, environment="sta", release_name=None):
    import fcntl

    project = f"im-server-{environment}"
    lock_path = PRE_LOCK if environment == "pre" else root / "deployment.lock"
    with lock_path.open("a+b" if environment == "pre" else "r+b") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        current = inspect_container(project)
        active, files, envfile = active_layout(root, environment, current)
        release = active
        if release_name is not None:
            if not re.fullmatch(r"[0-9a-f]{40}", release_name):
                raise ValueError("release must be a full 40-character lowercase Git commit")
            release = root / "releases" / release_name
        switching = release != active
        if switching:
            files = [release / path.relative_to(active) for path in files]
            envfile = release / f"{environment}-release.env"
        stack = release / "deploy" / environment
        required = [envfile, *files]
        if environment == "pre":
            required.append(stack / "nginx-im.conf")
        else:
            required.extend([stack / "db.py", release / "sql" / "imserver.sql"])
        for path in required:
            if not path.is_file() or path.resolve(strict=True) != path:
                raise RuntimeError(f"missing or indirect release file: {path.relative_to(release)}")

        args = ["docker", "compose", "-p", project, "--env-file", str(envfile)]
        for path in files:
            args.extend(["-f", str(path)])
        env = {key: value for key, value in os.environ.items()
               if key not in RELEASE_ENV_KEYS and not key.startswith("COMPOSE_")}
        config = json.loads(subprocess.check_output(args + ["config", "--format", "json"], env=env, text=True))
        if config.get("name") != project or set(config["services"]) != {SERVICE}:
            raise RuntimeError("rendered Compose project or services differ from the expected IM target")
        service = config["services"][SERVICE]
        mounts = [item for item in service.get("volumes", []) if item.get("target") == "/opt/conf/config.yml"]
        if len(mounts) != 1 or mounts[0].get("type") != "bind" or (
            mounts[0].get("source") != str(root / "secrets" / "config.yml")
        ):
            raise RuntimeError("rendered runtime config does not belong to the selected environment")

        image = service.get("image", "")
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", image):
            raise RuntimeError("release must pin the loaded image by ID")
        if switching:
            installed = subprocess.check_output(
                ["docker", "image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", image], text=True,
            ).strip()
            if installed != f"{image} linux/amd64":
                raise RuntimeError("target image is not the pinned linux/amd64 image on this host")
        elif image != current["Image"]:
            raise RuntimeError("rendered image differs from the current pinned IM image")

        if environment == "sta":
            check_database(root, active / "deploy" / "sta" / "db.py")
            if switching:
                check_sta_target_config(root, stack / "db.py")
        else:
            nginx_config = pre_nginx_config(stack / "nginx-im.conf")
            nginx_test()
        print(f"{environment.upper()} checks passed for {release.name}, image {image}", flush=True)
        if check_only:
            return

        subprocess.run(args + [
            "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate",
            "--wait", "--wait-timeout", "120" if environment == "pre" else "90", SERVICE,
        ], env=env, pass_fds=(lock.fileno(),), check=True)
        result = inspect_container(project)
        state = result["State"]
        if (result["Id"] == current["Id"] or result["Image"] != image or not state["Running"]
                or (state.get("Health") or {}).get("Status") != "healthy"):
            raise RuntimeError("the replacement container did not verify as healthy on the pinned image")
        if active_layout(root, environment, result) != (release, files, envfile):
            raise RuntimeError("replacement container is not using the selected release")
        if environment == "pre":
            apply_pre_nginx(*nginx_config)
        elif switching:
            check_database(root, stack / "db.py")
        print(f"{environment.upper()} IM is healthy in container {result['Id'][:12]}", flush=True)


def interrupt(signum, _frame):
    raise InterruptedError(f"received signal {signum}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--environment", choices=("sta", "pre"), default="sta")
    parser.add_argument("--check", action="store_true", help="verify the selected release without deployment")
    parser.add_argument("--release", help="full Git commit of an already prepared release directory")
    args = parser.parse_args()
    if os.name != "posix" or os.geteuid() != 0:
        parser.exit(1, "Run this script as root on the IM deployment host.\n")
    signal.signal(signal.SIGHUP, interrupt)
    signal.signal(signal.SIGTERM, interrupt)
    root = Path(f"/opt/43chat-im-{args.environment}")
    try:
        redeploy(root, args.check, args.environment, args.release)
    except BlockingIOError:
        parser.exit(1, f"Another {args.environment.upper()} deployment holds the deployment lock.\n")
    except (OSError, RuntimeError, ValueError, KeyError, IndexError, subprocess.CalledProcessError, KeyboardInterrupt) as error:
        parser.exit(1, f"{args.environment.upper()} deployment stopped: {error}\n")


if __name__ == "__main__":
    main()
