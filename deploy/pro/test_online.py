import hashlib
import io
import os
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import online


OLD = "sha256:" + "a" * 64
NEW = "sha256:" + "b" * 64
REV = "c" * 40


class OnlineTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.folder = Path(tmp.name)
        self.envfile = self.folder / "online-release.env"
        self.content = ("# deployment\r\nIM_SERVER_IMAGE=" + OLD + "\r\nIM_DB_HOST=example.test\r\n").encode()
        self.envfile.write_bytes(self.content)
        self.envfile.chmod(0o600)

    def test_only_image_pin_changes(self):
        updated = online.repin(self.content, OLD, NEW)
        self.assertEqual(updated, self.content.replace(OLD.encode(), NEW.encode()))
        for bad in (self.content * 2, b"", self.content.replace(OLD.encode(), b"latest"),
                    self.content.replace(OLD.encode(), NEW.encode())):
            with self.assertRaises(ValueError):
                online.repin(bad, OLD, NEW)

    def test_schema_gate_rejects_missing_older_and_newer(self):
        online.check_schema("20261218", "20261218")
        for bad in ("", "20261217", "20261223", "20261218\n20261218", None):
            with self.assertRaises(ValueError):
                online.check_schema(bad, "20261218")

    def test_archive_rejects_links_extra_files_and_wrong_digest(self):
        archive = self.folder / "bundle.tar.gz"
        for extra in (None, "config.yml", "../imserver", "link"):
            with self.subTest(extra=extra), tempfile.TemporaryDirectory() as folder:
                with tarfile.open(archive, "w:gz") as tar:
                    for name in ["imserver", "im-schema-check"] + ([extra] if extra else []):
                        entry = tarfile.TarInfo(name)
                        entry.size = 4
                        if name == "link":
                            entry.type = tarfile.SYMTYPE
                            entry.linkname = "/etc"
                        tar.addfile(entry, io.BytesIO(b"test"))
                digest = hashlib.sha256(archive.read_bytes()).hexdigest()
                with self.assertRaises(ValueError):
                    online.unpack(archive, "0" * 64, Path(folder))
                if extra:
                    with self.assertRaises(ValueError):
                        online.unpack(archive, digest, Path(folder))
                else:
                    online.unpack(archive, digest, Path(folder))
                    self.assertEqual((Path(folder) / "imserver").read_bytes(), b"test")

    def test_rejects_changed_configuration_before_update(self):
        self.envfile.write_bytes(self.content + b"# changed\n")
        with self.assertRaises(ValueError):
            online.install_pin(self.envfile, self.content, OLD, NEW)
        self.assertEqual(self.envfile.read_bytes(), self.content + b"# changed\n")

    def test_rollback_pin_saved_before_switch_without_exposing_env(self):
        online.install_pin(self.envfile, self.content, OLD, NEW)
        previous = self.folder / "online-release.env.previous"
        self.assertEqual(previous.read_bytes(), self.content)
        self.assertEqual(self.envfile.read_bytes(), self.content.replace(OLD.encode(), NEW.encode()))
        if os.name == "posix":
            self.assertEqual(self.envfile.stat().st_mode & 0o777, 0o600)
            self.assertEqual(previous.stat().st_mode & 0o777, 0o600)

    def test_check_does_not_run_apply_or_create_images(self):
        with patch.object(online, "inspect_active", return_value=("id", REV, OLD, None)), \
             patch.object(online, "find_image", return_value=None), \
             patch.object(online, "runtime_base", return_value=OLD), \
             patch.object(online, "apply") as apply, patch.object(online, "build") as build:
            result = online.execute(online.parse_args(["--check", "--release", "d" * 40]))
            self.assertEqual(result["running"], REV)
            self.assertIsNone(result["database"])
            self.assertIsNone(result["image"])
            build.assert_not_called()
            apply.assert_not_called()

    def test_stale_container_fails_before_any_change(self):
        with patch.object(online, "inspect_active", return_value=("b" * 64, REV, OLD, None)), \
             patch.object(online, "apply") as apply, patch.object(online, "build") as build:
            args = online.parse_args(["--deploy", "--release", "d" * 40, "--expected-id", "a" * 64,
                                      "--from-schema", "20261218", "--to-schema", "20261223"])
            with self.assertRaisesRegex(ValueError, "changed"):
                online.execute(args)
            build.assert_not_called()
            apply.assert_not_called()

    def test_pre_switch_compose_failure_leaves_original_pin(self):
        old = ("1" * 64, REV, OLD, "20261218")
        target = "d" * 40
        args = online.parse_args(["--deploy", "--release", target, "--expected-id", old[0],
                                  "--from-schema", "20261218", "--to-schema", "20261223"])
        def config(image):
            return {"services": {"im-server": {"image": image}}}

        with patch.object(online, "ENVFILE", self.envfile), \
             patch.object(online, "inspect_active", return_value=old), \
             patch.object(online, "candidate_schema", return_value="20261218"), \
             patch.object(online, "render", side_effect=[config(OLD), config(NEW), RuntimeError("render")]), \
             self.assertRaisesRegex(RuntimeError, "render"):
            online.apply(args, None, old, NEW)
        self.assertEqual(self.envfile.read_bytes(), self.content)

    def test_database_mismatch_keeps_running_release_and_pin(self):
        old = ("1" * 64, REV, OLD, None)
        args = online.parse_args(["--deploy", "--release", "d" * 40, "--expected-id", old[0],
                                  "--from-schema", "20261218", "--to-schema", "20261223"])
        with patch.object(online, "ENVFILE", self.envfile), \
             patch.object(online, "candidate_schema", return_value="20261223"), \
             patch.object(online, "render", side_effect=lambda image=None: {
                 "services": {"im-server": {"image": image or OLD}}}), \
             patch.object(online, "compose") as compose, self.assertRaisesRegex(ValueError, "schema"):
            online.apply(args, None, old, NEW)
        compose.assert_not_called()
        self.assertEqual(self.envfile.read_bytes(), self.content)
        self.assertFalse(self.envfile.with_suffix(".env.previous").exists())


if __name__ == "__main__":
    unittest.main()
