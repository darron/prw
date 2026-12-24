import hashlib
import subprocess
import tempfile
import unittest
from pathlib import Path

from release_artifacts import package, write_checksums
from update_homebrew import update


class FormulaUpdateTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.tap = Path(self.tmp.name) / 'tap'
        (self.tap / 'Formula').mkdir(parents=True)
        self.path = self.tap / 'Formula' / 'prw.rb'
        self.revision = 'd' * 40
        self.assets = Path(self.tmp.name) / 'assets'
        self.make_assets(self.assets, 'v0.12.0')
        previous = Path(self.tmp.name) / 'previous'
        self.make_assets(previous, 'v0.11.0')
        self.assertTrue(self.apply('v0.11.0', previous))
        self.original = self.path.read_text()

    def make_assets(self, directory, tag):
        directory.mkdir()
        binary = Path(self.tmp.name) / 'binary'
        license_path = Path(self.tmp.name) / 'LICENSE'
        license_path.write_text('MIT fixture')
        for os_name, arch in [('darwin', 'amd64'), ('darwin', 'arm64'), ('linux', 'amd64'), ('linux', 'arm64')]:
            binary.write_bytes((os_name + ':' + arch).encode())
            package(binary, license_path, directory, tag, os_name, arch)
        write_checksums(directory, tag)

    def apply(self, tag='v0.12.0', assets=None, revision=None):
        return update(self.tap, tag, assets or self.assets, revision or self.revision)

    def test_sha256_git_revision_and_retry(self):
        revision = 'f' * 64
        self.assertTrue(self.apply(revision=revision))
        self.assertIn('sha=' + revision + ' clean', self.path.read_text())
        self.assertFalse(self.apply(revision=revision))
        for length in (41, 63, 65):
            with self.assertRaisesRegex(ValueError, 'revision'):
                self.apply(revision='f' * length)

    def test_updates_formula_to_four_exact_release_assets(self):
        other = self.tap / 'Formula' / 'other.rb'
        other.write_text('untouched')
        self.assertTrue(self.apply())
        result = self.path.read_text()
        # A wrong target URL or digest would make Homebrew fetch different bytes.
        for filename in ['prw_0.12.0_darwin_amd64.tar.gz', 'prw_0.12.0_darwin_arm64.tar.gz',
                         'prw_0.12.0_linux_amd64.tar.gz', 'prw_0.12.0_linux_arm64.tar.gz']:
            digest = hashlib.sha256((self.assets / filename).read_bytes()).hexdigest()
            self.assertIn('https://github.com/darron/prw/releases/download/v0.12.0/' + filename, result)
            self.assertIn('sha256 "' + digest + '"', result)
        self.assertNotIn('depends_on', result)
        self.assertNotIn('head ', result)
        self.assertNotIn('system "go"', result)
        self.assertIn('bin.install "prw"', result)
        self.assertIn('skip_clean "bin/prw"', result)
        self.assertIn('service do', result)
        self.assertIn('run [opt_bin/"prw", "daemon", "run", "--service", "homebrew"]', result)
        self.assertIn('keep_alive true', result)
        self.assertIn(self.revision, result)
        self.assertEqual(other.read_text(), 'untouched')
        subprocess.run(['ruby', '-c', str(self.path)], check=True, capture_output=True)
        self.assertFalse(self.apply())

    def test_existing_formula_gains_service_without_changing_metadata(self):
        self.apply()
        expected = self.path.read_text()
        start, end = expected.index("  service do"), expected.index("  test do")
        self.path.write_text(expected[:start] + expected[end:])
        with self.assertRaisesRegex(ValueError, "same release"):
            self.apply(revision='a' * 40)
        self.assertTrue(self.apply())
        self.assertEqual(self.path.read_text(), expected)
        self.assertFalse(self.apply())

    def test_binary_formula_updates_and_refuses_downgrade(self):
        self.apply()
        next_assets = Path(self.tmp.name) / 'next'
        self.make_assets(next_assets, 'v0.13.0')
        self.assertTrue(self.apply('v0.13.0', next_assets))
        previous = self.path.read_bytes()
        with self.assertRaisesRegex(ValueError, 'downgrade'):
            self.apply()
        self.assertEqual(previous, self.path.read_bytes())

    def test_rejects_corrupt_missing_extra_or_symlinked_assets_without_writing(self):
        archive = self.assets / 'prw_0.12.0_linux_arm64.tar.gz'
        original = archive.read_bytes()
        archive.write_bytes(b'tampered')
        with self.assertRaises(ValueError):
            self.apply()
        archive.write_bytes(original)
        checksum = self.assets / 'prw_0.12.0_darwin_arm64.tar.gz.sha256'
        text = checksum.read_text()
        checksum.unlink()
        with self.assertRaises(ValueError):
            self.apply()
        checksum.symlink_to(self.assets / 'SHA256SUMS')
        with self.assertRaises(ValueError):
            self.apply()
        checksum.unlink()
        checksum.write_text(text)
        extra = self.assets / 'extra'
        extra.write_text('unexpected')
        with self.assertRaises(ValueError):
            self.apply()
        self.assertEqual(self.path.read_text(), self.original)

    def test_rejects_unstable_injected_tags_and_bad_revisions(self):
        for tag in ['v0.12.0-rc1', '0.12.0', 'v01.0.0', 'v1.0.0"\nother', '../../main', 'v1.0.0;pwd']:
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                self.apply(tag)
        for revision in ['d' * 39, 'D' * 40, 'z' * 40, 'sha -X main.other=value']:
            with self.subTest(revision=revision), self.assertRaises(ValueError):
                self.apply(revision=revision)
        self.assertEqual(self.path.read_text(), self.original)

    def test_rejects_missing_duplicate_or_unexpected_formula(self):
        for text in ['', self.original * 2, self.original.replace('darron/prw/releases', 'other/project/archive')]:
            self.path.write_text(text)
            with self.assertRaises(ValueError):
                self.apply()
            self.assertEqual(self.path.read_text(), text)

    def test_refuses_manual_changes(self):
        for text in [self.original.replace('  def install', '  service do\n    run "custom"\n  end\n\n  def install'),
                     self.original.replace('  license "MIT"', '  license "Apache-2.0"')]:
            self.path.write_text(text)
            with self.assertRaisesRegex(ValueError, 'binary formula'):
                self.apply()
            self.assertEqual(text, self.path.read_text())

    def test_refuses_changed_metadata_for_same_binary_release(self):
        self.apply()
        original = self.path.read_bytes()
        with self.assertRaisesRegex(ValueError, 'same release'):
            self.apply(revision='e' * 40)
        self.assertEqual(original, self.path.read_bytes())

    def test_rejects_symlink_formula(self):
        backup = self.path.with_suffix('.backup')
        self.path.rename(backup)
        self.path.symlink_to(backup)
        with self.assertRaises(ValueError):
            self.apply()
        self.assertEqual(backup.read_text(), self.original)

    def test_numeric_order_and_binary_slot_tampering(self):
        self.apply()
        original = self.path.read_text()
        for text in [original.replace('darwin_arm64.tar.gz', 'darwin_amd64.tar.gz'),
                     original.replace('releases/download/v0.12.0/', 'releases/download/v0.11.0/'),
                     original.replace('  def install', '  version "0.12.0"\n\n  def install')]:
            self.path.write_text(text)
            with self.assertRaises(ValueError):
                self.apply()
            self.assertEqual(text, self.path.read_text())
        self.path.write_text(self.original.replace('0.11.0', '0.9.0'))
        self.assertTrue(self.apply())


if __name__ == '__main__':
    unittest.main()
