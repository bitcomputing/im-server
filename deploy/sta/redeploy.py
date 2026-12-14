#!/usr/bin/env python3
"""Check or deploy a prepared STA or PRE IM release on its Linux host."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import tarfile
import tempfile
import time


SERVICE = "im-server"
# Both deployed IM environments use this preloaded Linux/amd64 runtime base.
RUNTIME_IMAGE = "sha256:45c674cd6046875e63539e9c973bfb9d562f928295269945778671c79b265a0b"
IMAGE_PIN = re.compile(r"^IM_SERVER_IMAGE=(.*)$", re.MULTILINE)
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


def read_release_env(path):
    if not path.is_file() or path.resolve(strict=True) != path:
        raise RuntimeError(f"missing or indirect release environment file: {path.name}")
    text = path.read_text(encoding="utf-8")
    values = IMAGE_PIN.findall(text)
    if len(values) != 1:
        raise RuntimeError(f"expected one IM_SERVER_IMAGE in {path.name}")
    image = values[0].strip()
    if len(image) > 1 and image[0] in ("'", '"') and image[-1] == image[0]:
        image = image[1:-1]
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", image):
        raise RuntimeError(f"{path.name} does not pin an image ID")
    return text, image


def release_needs_build(release, environment):
    if release.is_symlink():
        raise RuntimeError("release directory cannot be a symlink")
    if not release.exists():
        return True
    _, image = read_release_env(release / f"{environment}-release.env")
    result = subprocess.run(["docker", "image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", image],
                            capture_output=True, text=True)
    if result.returncode and "no such image" in result.stderr.lower():
        return True
    if result.returncode:
        raise RuntimeError("could not check whether the release image is loaded")
    if result.stdout.strip() != f"{image} linux/amd64":
        raise RuntimeError("target image is not the pinned linux/amd64 image on this host")
    return False


def digest(path):
    checksum = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            checksum.update(chunk)
    return checksum.hexdigest()


def prepare_release(root, environment, release, archive, checksum):
    import fcntl

    archive_pattern = rf"43chat-im-{environment}-{release.name}-[0-9a-f]{{32}}\.tar\.gz"
    if (archive.parent != Path("/tmp") or not re.fullmatch(archive_pattern, archive.name)
            or archive.is_symlink() or not archive.is_file()):
        raise RuntimeError("unexpected upload archive")
    lock_path = PRE_LOCK if environment == "pre" else root / "deployment.lock"
    with lock_path.open("a+b" if environment == "pre" else "r+b") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        current = inspect_container(f"im-server-{environment}")
        active, files, current_env = active_layout(root, environment, current)
        if release == active or not release_needs_build(release, environment):
            return

        target_env = release / f"{environment}-release.env"
        env_template, _ = read_release_env(target_env if release.exists() else current_env)
        with tempfile.TemporaryDirectory(prefix=".prepare-", dir=release.parent) as folder:
            staging = Path(folder)
            copied = staging / "archive.tar.gz"
            shutil.copyfile(archive, copied)
            if digest(copied) != checksum:
                raise RuntimeError("uploaded release archive checksum mismatch")
            payload = staging / "release"
            payload.mkdir()
            with tarfile.open(copied, "r:gz") as bundle:
                if any(not (member.isfile() or member.isdir()) for member in bundle.getmembers()):
                    raise RuntimeError("release archive must contain regular files and directories")
                bundle.extractall(payload, filter="data")
            required = [file.relative_to(active) for file in files]
            required.append("imserver")
            if environment == "sta":
                required.extend(["deploy/sta/db.py", "sql/imserver.sql"])
            else:
                required.append("deploy/pre/nginx-im.conf")
            for name in required:
                if not (payload / name).is_file() or (release.exists() and name != "imserver"
                                                       and not (release / name).is_file()):
                    raise RuntimeError(f"release is missing {name}")

            base = subprocess.check_output(
                ["docker", "image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", RUNTIME_IMAGE],
                text=True,
            ).strip()
            if base != f"{RUNTIME_IMAGE} linux/amd64":
                raise RuntimeError("preloaded IM runtime image is missing or incompatible")
            binary = digest(payload / "imserver")
            # Build from the approved runtime base; archive contents do not control the Docker recipe.
            (payload / "Dockerfile").write_text(
                f"FROM {RUNTIME_IMAGE}\nCOPY imserver /opt/imserver\nRUN chmod 0755 /opt/imserver\n",
                encoding="utf-8",
            )
            iidfile = staging / "image-id"
            # The legacy builder resolves a local image ID in FROM without a registry lookup.
            build_env = dict(os.environ, DOCKER_BUILDKIT="0")
            subprocess.run([
                "docker", "build", "--network=none", "--pull=false", "--iidfile", str(iidfile),
                "--label", f"org.opencontainers.image.revision={release.name}",
                "-t", f"43chat-im-{environment}:{release.name}", str(payload),
            ], check=True, env=build_env, pass_fds=(lock.fileno(),))
            image = iidfile.read_text(encoding="utf-8").strip()
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", image):
                raise RuntimeError("Docker build did not return an image ID")
            actual = subprocess.check_output(
                ["docker", "run", "--rm", "--network", "none", "--read-only", "--entrypoint",
                 "sha256sum", image, "/opt/imserver"], text=True,
            ).split()
            if not actual or actual[0] != binary:
                raise RuntimeError("built image does not contain the uploaded IM binary")

            prepared_env = payload / target_env.name
            prepared_env.write_text(IMAGE_PIN.sub(f"IM_SERVER_IMAGE={image}", env_template), encoding="utf-8")
            prepared_env.chmod(0o600)
            if release.exists():
                os.replace(prepared_env, target_env)
            else:
                os.rename(payload, release)
            print(f"{environment.upper()} prepared release {release.name}, image {image}", flush=True)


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


def check_pre_nginx_route():
    for _ in range(10):
        if pre_health("http://127.0.0.1/health", "-H", "Host: wsim-pre.43chat.cn"):
            return
        time.sleep(1)
    raise RuntimeError("PRE Nginx origin route did not return HTTP 200")


def apply_pre_nginx(candidate, previous):
    if not pre_health("http://127.0.0.1:19103/health"):
        raise RuntimeError("PRE IM origin did not return HTTP 200")
    if candidate == previous:
        check_pre_nginx_route()
        print("PRE Nginx route is healthy with the existing configuration.", flush=True)
        return

    with tempfile.TemporaryDirectory(prefix=".43chat-im-pre.", dir=PRE_NGINX_SITE.parent) as tmp:
        directory = Path(tmp)
        backup = directory / "previous"
        success = False
        installed = False
        try:
            if previous is not None:
                shutil.copy2(PRE_NGINX_SITE, backup)
            replacement = directory / "new"
            replacement.write_bytes(candidate)
            replacement.chmod(0o644)
            installed = True
            os.replace(replacement, PRE_NGINX_SITE)
            nginx_test()
            subprocess.run(["systemctl", "reload", "nginx"], check=True)
            check_pre_nginx_route()
            success = True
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
            candidate, previous = nginx_config
            if candidate != previous:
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
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--check", action="store_true", help="verify the selected release without deployment")
    mode.add_argument("--build-status", action="store_true", help=argparse.SUPPRESS)
    mode.add_argument("--prepare", type=Path, help=argparse.SUPPRESS)
    parser.add_argument("--archive-sha256", help=argparse.SUPPRESS)
    parser.add_argument("--release", help="full Git commit of the release directory")
    args = parser.parse_args()
    if os.name != "posix" or os.geteuid() != 0:
        parser.exit(1, "Run this script as root on the IM deployment host.\n")
    signal.signal(signal.SIGHUP, interrupt)
    signal.signal(signal.SIGTERM, interrupt)
    root = Path(f"/opt/43chat-im-{args.environment}")
    try:
        if args.build_status or args.prepare:
            if not args.release or not re.fullmatch(r"[0-9a-f]{40}", args.release):
                raise ValueError("preparation requires a full 40-character lowercase Git commit")
            release = root / "releases" / args.release
            if args.build_status:
                current = inspect_container(f"im-server-{args.environment}")
                active, _, _ = active_layout(root, args.environment, current)
                print("build" if release != active and release_needs_build(release, args.environment) else "ready")
            else:
                if not re.fullmatch(r"[0-9a-f]{64}", args.archive_sha256 or ""):
                    raise ValueError("preparation requires an archive SHA-256")
                prepare_release(root, args.environment, release, args.prepare, args.archive_sha256)
        else:
            redeploy(root, args.check, args.environment, args.release)
    except BlockingIOError:
        parser.exit(1, f"Another {args.environment.upper()} deployment holds the deployment lock.\n")
    except (OSError, RuntimeError, ValueError, KeyError, IndexError, subprocess.CalledProcessError, KeyboardInterrupt) as error:
        parser.exit(1, f"{args.environment.upper()} deployment stopped: {error}\n")


if __name__ == "__main__":
    main()
