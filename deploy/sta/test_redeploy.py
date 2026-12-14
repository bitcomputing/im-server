from copy import deepcopy
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import redeploy


@unittest.skipUnless(os.name == "posix", "STA redeployment uses a Linux file lock")
class RedeployTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.release = self.root / "releases" / ("a" * 40)
        deploy = self.release / "deploy" / "sta"
        deploy.mkdir(parents=True)
        self.envfile = self.release / "sta-release.env"
        self.files = [deploy / "compose.yml", deploy / "compose.mindlink.yml"]
        for path in [self.root / "deployment.lock", self.envfile, *self.files, deploy / "db.py"]:
            path.touch()
        (self.release / "sql").mkdir()
        (self.release / "sql" / "imserver.sql").touch()
        self.image = "sha256:" + "b" * 64
        self.container = {
            "Id": "old-container",
            "Image": self.image,
            "Config": {"Labels": {
                "com.docker.compose.project": "im-server-sta",
                "com.docker.compose.service": "im-server",
                "com.docker.compose.project.environment_file": str(self.envfile),
                "com.docker.compose.project.config_files": ",".join(map(str, self.files)),
            }},
            "State": {"Running": True, "Health": {"Status": "healthy"}},
        }
        capture = patch("redeploy.subprocess.check_output")
        run = patch("redeploy.subprocess.run")
        self.output = capture.start()
        self.run = run.start()
        self.addCleanup(capture.stop)
        self.addCleanup(run.stop)

    def outputs(self, image, *containers, environment="sta", image_inspect=None):
        config = {"name": f"im-server-{environment}", "services": {"im-server": {
            "image": image,
            "volumes": [{"type": "bind", "source": str(self.root / "secrets" / "config.yml"),
                         "target": "/opt/conf/config.yml"}],
        }}}
        outputs = [json.dumps([self.container]), json.dumps(config)]
        if image_inspect is not None:
            outputs.append(image_inspect)
        self.output.side_effect = outputs + [json.dumps([c]) for c in containers]

    def prepared_release(self):
        release = self.root / "releases" / ("c" * 40)
        stack = release / "deploy" / "sta"
        stack.mkdir(parents=True)
        for path in (release / "sta-release.env", stack / "compose.yml",
                     stack / "compose.mindlink.yml", stack / "db.py"):
            path.touch()
        (release / "sql").mkdir()
        (release / "sql" / "imserver.sql").touch()
        return release

    def replacement(self, release, image):
        container = deepcopy(self.container)
        container.update(Id="new-container", Image=image)
        labels = container["Config"]["Labels"]
        for suffix in ("environment_file", "config_files"):
            name = "com.docker.compose.project." + suffix
            labels[name] = labels[name].replace(str(self.release), str(release))
        return container

    def test_build_status_requires_a_missing_release_or_image(self):
        release = self.root / "releases" / ("c" * 40)
        self.assertTrue(redeploy.release_needs_build(release, "sta"))
        release.mkdir()
        envfile = release / "sta-release.env"
        envfile.write_text(f"IM_SERVER_IMAGE={self.image}\n", encoding="utf-8")
        self.run.return_value = subprocess.CompletedProcess([], 0, f"{self.image} linux/amd64\n", "")
        self.assertFalse(redeploy.release_needs_build(release, "sta"))
        self.run.return_value = subprocess.CompletedProcess([], 1, "", "No such image")
        self.assertTrue(redeploy.release_needs_build(release, "sta"))
        self.run.return_value = subprocess.CompletedProcess([], 1, "", "Cannot connect to Docker")
        with self.assertRaises(RuntimeError):
            redeploy.release_needs_build(release, "sta")

    def test_build_status_preserves_incomplete_release(self):
        release = self.root / "releases" / ("c" * 40)
        release.mkdir()
        with self.assertRaisesRegex(RuntimeError, "release environment file"):
            redeploy.release_needs_build(release, "sta")
        self.run.assert_not_called()

    def test_check_only_reads_active_release_and_database(self):
        self.outputs(self.image)
        with patch.dict(os.environ, {"IM_SERVER_IMAGE": "wrong", "MINDLINK_AUTHORITY_DSN": "wrong"}):
            redeploy.redeploy(self.root, check_only=True)
        rendered = self.output.call_args.args[0]
        self.assertEqual(rendered[rendered.index("--env-file") + 1], str(self.envfile))
        self.assertEqual([rendered[i + 1] for i, arg in enumerate(rendered) if arg == "-f"],
                         list(map(str, self.files)))
        self.assertNotIn("IM_SERVER_IMAGE", self.output.call_args.kwargs["env"])
        self.assertNotIn("MINDLINK_AUTHORITY_DSN", self.output.call_args.kwargs["env"])
        self.run.assert_called_once()
        self.assertIn("check", self.run.call_args.args[0])

    def test_recreates_only_im_with_the_active_image(self):
        self.outputs(self.image, dict(self.container, Id="new-container"))
        redeploy.redeploy(self.root, check_only=False)
        args = self.run.call_args.args[0]
        self.assertEqual(args[args.index("up"):], [
            "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate",
            "--wait", "--wait-timeout", "90", "im-server",
        ])
        self.assertEqual(self.run.call_count, 2)
        self.assertEqual(self.output.call_count, 3)

    def test_different_image_is_rejected_before_any_change(self):
        self.outputs("sha256:" + "c" * 64)
        with self.assertRaisesRegex(RuntimeError, "image"):
            redeploy.redeploy(self.root, check_only=False)
        self.run.assert_not_called()

    def test_foreign_project_is_rejected_before_any_change(self):
        self.container["Config"]["Labels"]["com.docker.compose.project"] = "im-server-pre"
        self.outputs(self.image)
        with self.assertRaisesRegex(RuntimeError, "project"):
            redeploy.redeploy(self.root, check_only=False)
        self.run.assert_not_called()

    def test_deploy_prepared_sta_release_checks_database_before_and_after(self):
        target = self.prepared_release()
        image = "sha256:" + "d" * 64
        self.outputs(image, self.replacement(target, image), image_inspect=image + " linux/amd64")
        redeploy.redeploy(self.root, check_only=False, release_name=target.name)
        before, config, up, after = self.run.call_args_list
        self.assertIn(str(self.release / "deploy" / "sta" / "db.py"), before.args[0])
        self.assertIn(str(target / "deploy" / "sta" / "db.py"), config.args[0])
        self.assertIn(str(target / "sta-release.env"), up.args[0])
        self.assertIn("--force-recreate", up.args[0])
        self.assertIn(str(target / "deploy" / "sta" / "db.py"), after.args[0])

    def test_new_release_check_rejects_wrong_platform_before_change(self):
        target = self.prepared_release()
        image = "sha256:" + "d" * 64
        self.outputs(image, image_inspect=image + " linux/arm64")
        with self.assertRaisesRegex(RuntimeError, "linux/amd64"):
            redeploy.redeploy(self.root, check_only=True, release_name=target.name)
        self.run.assert_not_called()

    def test_new_sta_release_with_incompatible_config_stops_before_deployment(self):
        target = self.prepared_release()
        image = "sha256:" + "d" * 64
        self.outputs(image, image_inspect=image + " linux/amd64")
        self.run.side_effect = [None, subprocess.CalledProcessError(1, "target-config")]
        with self.assertRaisesRegex(RuntimeError, "cannot read the current configuration"):
            redeploy.redeploy(self.root, check_only=False, release_name=target.name)
        self.assertEqual(self.run.call_count, 2)

    def test_pre_checks_existing_release_without_deploying_or_reloading(self):
        stack = self.release / "deploy" / "pre"
        stack.mkdir()
        env_path = self.release / "pre-release.env"
        env_path.touch()
        files = [stack / "compose.yml", stack / "compose.mindlink.yml"]
        for path in files:
            path.touch()
        marker = b"# Managed by deploy/pre/deploy.sh for 43chat pre.\n"
        (stack / "nginx-im.conf").write_bytes(marker)
        site = self.root / "pre.conf"
        site.write_bytes(marker)
        labels = self.container["Config"]["Labels"]
        labels["com.docker.compose.project"] = "im-server-pre"
        labels["com.docker.compose.project.environment_file"] = str(env_path)
        labels["com.docker.compose.project.config_files"] = ",".join(map(str, files))
        self.outputs(self.image, environment="pre")
        self.run.return_value.returncode = 1
        self.run.return_value.stderr = 'host not found in upstream "search.example.test"'
        with (
            patch.object(redeploy, "PRE_LOCK", self.root / "deployment.lock", create=True),
            patch.object(redeploy, "PRE_NGINX_SITE", site, create=True),
        ):
            redeploy.redeploy(self.root, check_only=True, environment="pre")
            self.assertIn(str(env_path), self.output.call_args.args[0])
            self.run.assert_not_called()

            (stack / "nginx-im.conf").write_bytes(marker + b"# changed site\n")
            self.outputs(self.image, environment="pre")
            with self.assertRaisesRegex(RuntimeError, "host not found in upstream"):
                redeploy.redeploy(self.root, check_only=False, environment="pre")
        self.run.assert_called_once()
        self.assertEqual(self.run.call_args.args[0], ["nginx", "-t"])
        self.assertEqual(site.read_bytes(), marker)

    def test_pre_switches_to_selected_image_and_checks_nginx_after_container(self):
        environment = "pre"
        envfiles = []
        for release in (self.release, self.root / "releases" / ("c" * 40)):
            stack = release / "deploy" / environment
            stack.mkdir(parents=True)
            envfile = release / "pre-release.env"
            envfiles.append(envfile)
            envfile.touch()
            (stack / "compose.yml").touch()
            (stack / "compose.mindlink.yml").touch()
            (stack / "nginx-im.conf").write_bytes(redeploy.PRE_NGINX_MARKER + b"\n")
        site = self.root / "pre.conf"
        site.write_bytes(redeploy.PRE_NGINX_MARKER + b"\n")
        labels = self.container["Config"]["Labels"]
        labels["com.docker.compose.project"] = "im-server-pre"
        labels["com.docker.compose.project.environment_file"] = str(envfiles[0])
        labels["com.docker.compose.project.config_files"] = ",".join(
            str(envfiles[0].parent / "deploy" / environment / file.name) for file in self.files
        )
        image = "sha256:" + "d" * 64
        self.outputs(image, self.replacement(envfiles[1].parent, image),
                     environment=environment, image_inspect=image + " linux/amd64")
        def run(args, **kwargs):
            if args == ["nginx", "-t"]:
                return subprocess.CompletedProcess(args, 1, "", 'host not found in upstream "search.example.test"')
            return subprocess.CompletedProcess(args, 0, "200", "")

        self.run.side_effect = run
        with patch.object(redeploy, "PRE_LOCK", self.root / "deployment.lock"), \
             patch.object(redeploy, "PRE_NGINX_SITE", site):
            redeploy.redeploy(self.root, check_only=False, environment=environment,
                              release_name=envfiles[1].parent.name)
        operations = [call.args[0] for call in self.run.call_args_list]
        self.assertEqual(len(operations), 3)
        self.assertIn(str(envfiles[1]), operations[0])
        self.assertIn("--force-recreate", operations[0])
        self.assertIn("http://127.0.0.1:19103/health", operations[1])
        self.assertIn("Host: wsim-pre.43chat.cn", operations[2])

    def test_failed_pre_nginx_route_restores_previous_site(self):
        site = self.root / "pre.conf"
        previous = redeploy.PRE_NGINX_MARKER + b"\n# old site\n"
        candidate = redeploy.PRE_NGINX_MARKER + b"\n# new site\n"
        site.write_bytes(previous)
        self.run.return_value.returncode = 0
        self.run.return_value.stderr = ""
        with patch.object(redeploy, "PRE_NGINX_SITE", site), \
             patch.object(redeploy, "pre_health", side_effect=[True] + [False] * 10), \
             patch.object(redeploy.time, "sleep"):
            with self.assertRaisesRegex(RuntimeError, "origin route"):
                redeploy.apply_pre_nginx(candidate, previous)
        self.assertEqual(site.read_bytes(), previous)
        calls = [call.args[0] for call in self.run.call_args_list]
        self.assertEqual(calls.count(["systemctl", "reload", "nginx"]), 2)
