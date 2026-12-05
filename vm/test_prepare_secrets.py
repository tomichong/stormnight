"""Exercise secret provisioning in temporary directories; never alter live secrets."""
import base64
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


class ProvisioningTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='stormnight-secrets-')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        (self.root / 'vm').mkdir()
        (self.root / '.devcontainer').mkdir()
        self.script = self.root / 'vm/prepare_secrets.py'
        shutil.copyfile(Path(__file__).with_name('prepare_secrets.py'), self.script)
        self.master = self.root / '.devcontainer/mm.runtime.env'

    def run_script(self, **overrides):
        env = dict(os.environ)
        env.pop('MM_BANK_ENCRYPTION_KEY', None)
        env['MM_EXISTING_VOLUME'] = '0'
        env.update(overrides)
        return subprocess.run([sys.executable, str(self.script)], env=env, capture_output=True)

    def test_persistence_and_permissions(self):
        self.assertEqual(self.run_script().returncode, 0)
        first = self.master.read_bytes()
        self.assertEqual(self.run_script(MM_EXISTING_VOLUME='1').returncode, 0)
        self.assertEqual(self.master.read_bytes(), first)
        for path in (self.root / '.devcontainer').glob('*.runtime.env'):
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)

    def test_missing_key_for_existing_volume(self):
        self.assertNotEqual(self.run_script(MM_EXISTING_VOLUME='1').returncode, 0)
        self.assertFalse(self.master.exists())

    def test_wrong_override_preserves_existing_key(self):
        self.assertEqual(self.run_script().returncode, 0)
        before = self.master.read_bytes()
        wrong = base64.b64encode(bytes(32)).decode()
        self.assertNotEqual(self.run_script(MM_BANK_ENCRYPTION_KEY=wrong).returncode, 0)
        self.assertEqual(self.master.read_bytes(), before)

    def test_invalid_key_not_persisted(self):
        self.assertNotEqual(self.run_script(MM_BANK_ENCRYPTION_KEY='invalid').returncode, 0)
        self.assertFalse(self.master.exists())


if __name__ == '__main__':
    unittest.main()
