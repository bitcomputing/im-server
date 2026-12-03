import copy
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import db


class DatabaseBoundaryTests(unittest.TestCase):
    def setUp(self):
        self.config = json.loads((Path(__file__).parent / "config.example.json").read_text())
        self.config["mysql"].update(address="rds:3306", password="synthetic-only")

    def load(self, config):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "config.yml"
            path.write_text(json.dumps(config))
            return db.load_config(path)

    def test_dedicated_config_and_special_password_roundtrip(self):
        self.config["mysql"]["password"] = "synthetic /@&'\"\\#$"
        self.assertEqual(self.load(self.config), self.config)
        self.assertEqual(db.option_quote('a"b\\c'), '"a\\"b\\\\c"')

    def test_existing_business_root_and_bad_endpoint_refused(self):
        for key, value in (("name", "chatbot43"), ("user", "root"), ("password", ""),
                           ("password", "line\nbreak"), ("address", "host;command:3306"),
                           ("address", "host:65536"), ("address", "prod.example.test:3306")):
            with self.subTest(key=key, value=value):
                config = copy.deepcopy(self.config)
                config["mysql"][key] = value
                with self.assertRaises(ValueError):
                    self.load(config)

    def test_only_escaped_dedicated_database_grants(self):
        db.validate_grants(["GRANT USAGE ON *.* TO 'user'@'host'",
                            r"GRANT ALL PRIVILEGES ON `im\_pre`.* TO 'user'@'host'"], "im_pre")
        for scope in ("*.*", "`chatbot43`.*", "`im_pre`.*", "`im\\_pre`.* WITH GRANT OPTION"):
            with self.subTest(scope=scope), self.assertRaises(ValueError):
                db.validate_grants(["GRANT ALL PRIVILEGES ON " + scope + " TO 'user'@'host'"], "im_pre")
        with self.assertRaises(ValueError):
            db.validate_grants(["GRANT `some_role`@`%` TO 'user'@'host'"], "im_pre")
        with self.assertRaises(ValueError):
            db.validate_grants(["GRANT USAGE ON *.* TO 'user'@'host' WITH GRANT OPTION"], "im_pre")

    def test_sql_client_disables_shell_commands_and_local_file_upload(self):
        client = db.Client(self.config)
        with patch("db.subprocess.run") as run:
            run.return_value.returncode = 0
            run.return_value.stdout = b"0\n"
            self.assertEqual(client.run("SELECT 0;"), "0\n")
            command = run.call_args.args[0]
            self.assertIn("--binary-mode", command)
            self.assertIn("--local-infile=0", command)
            options = command[1].split("=", 1)[1]
            self.assertTrue(command[1].startswith("--defaults-file="))
            environment = run.call_args.kwargs["env"]
            self.assertEqual(environment["MYSQL_TEST_LOGIN_FILE"], options + ".no-login")
            self.assertNotIn("MYSQL_PWD", environment)
            self.assertFalse(Path(options).exists())


if __name__ == "__main__":
    unittest.main()
