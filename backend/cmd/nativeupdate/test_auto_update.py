import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import auto_update as update


class UpdateTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        (self.base / "manager").mkdir()
        for name in (update.RUNTIME, update.MANAGER):
            (self.base / name).write_text("old")
        self.enterContext(patch.object(update, "BASE", self.base))
        self.service = self.enterContext(patch.object(update, "service"))
        self.health = self.enterContext(
            patch.object(update, "healthy", return_value=True)
        )
        self.empty = self.enterContext(
            patch.object(update, "empty_pool", return_value=True)
        )
        self.status = self.enterContext(
            patch.object(
                update,
                "status",
                return_value={
                    "version": "old",
                    "active_sessions": 0,
                    "running_runners": 0,
                },
            )
        )
        self.cli = self.enterContext(
            patch.object(update, "cli", side_effect=self.release)
        )

    def release(self, binary, action):
        if action == "apply":
            self.assertNotEqual(binary, self.base / update.MANAGER)
            binary.write_text("new")
        return {
            "current_version": "old",
            "latest_version": "new",
            "updated": action == "apply",
        }

    def pair(self, content, directory=None):
        for name in (update.RUNTIME, update.MANAGER):
            self.assertEqual(((directory or self.base) / name).read_text(), content)

    def test_installed_instance(self):
        with patch.multiple(
            update,
            **{
                k: getattr(update, k)
                for k in (
                    "UNIT",
                    "BASE",
                    "CONFIG_FILE",
                    "CONFIG",
                    "POOL",
                    "MANAGER",
                    "BINARIES",
                )
            },
        ):
            update.configure_instance(
                "agentapi-native-ci.service",
                self.base,
                "/etc/custom.json",
                "/etc/agentapi-native-ci/credentials.json",
            )
            self.assertEqual(update.CONFIG_FILE, Path("/etc/custom.json"))
            self.assertEqual(update.CONFIG, Path("/etc/agentapi-native-ci"))
            update.main()
            self.assertEqual((self.base / "ccplant").read_text(), "new")
            self.assertEqual((self.base / "manager/ccplant").read_text(), "old")
            self.assertEqual(
                (self.base / "previous-release/ccplant").read_text(), "old"
            )

    def test_upgrade(self):
        update.main()
        self.pair("new")
        self.pair("old", self.base / "previous-release")
        self.health.assert_called_once_with("new")

    def test_current(self):
        self.cli.side_effect = None
        self.cli.return_value = {"current_version": "old", "latest_version": "old"}
        update.main()
        self.service.assert_not_called()

    def test_busy(self):
        self.status.return_value["active_sessions"] = 1
        update.main()
        self.service.assert_not_called()
        self.assertEqual(self.cli.call_count, 1)

    def test_arrival_during_download(self):
        self.empty.side_effect = [True, False]
        update.main()
        self.service.assert_not_called()
        self.pair("old")

    def test_arrival_during_stop(self):
        self.empty.side_effect = [True, True, False]
        update.main()
        self.pair("old")
        self.service.assert_called_with("start")

    def test_verification_failed(self):
        self.cli.side_effect = [self.release(None, "check"), RuntimeError()]
        with self.assertRaises(RuntimeError):
            update.main()
        self.service.assert_not_called()
        self.pair("old")

    def test_rollback(self):
        self.health.side_effect = [False, True]
        with self.assertRaisesRegex(RuntimeError, "updated manager"):
            update.main()
        self.pair("old")
        self.health.assert_called_with("old")
