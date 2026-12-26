#!/usr/bin/env python3
"""`fizz --version` names the version and the variant.

    python3 tests/test_version.py    (FIZZ overrides the wrapper)
"""

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
FIZZ = os.environ.get("FIZZ", str(REPO / "fizz"))


def version(fizz, env=None):
    env = {k: v for k, v in os.environ.items() if k != "FIZZBEE_VERSION"} | (env or {})
    r = subprocess.run([fizz, "--version"], capture_output=True, text=True, env=env, timeout=30)
    return r.returncode, r.stdout.strip()


class VersionTest(unittest.TestCase):
    def test_wrapper(self):
        # The release tarball sets FIZZBEE_VERSION in fizz.env; a checkout
        # reports its git revision.
        code, out = version(FIZZ)
        self.assertEqual(code, 0)
        self.assertRegex(out, r"^fizzbee \S+ \((release|built from source), \S+/\S+\)$")

    def test_release(self):
        with tempfile.TemporaryDirectory() as d:
            shutil.copy(REPO / "fizz", d)
            Path(d, "fizz.env").write_text('FIZZBEE_VERSION="v9.8.7"\n')
            code, out = version(str(Path(d, "fizz")))
        self.assertEqual(code, 0)
        self.assertRegex(out, r"^fizzbee v9\.8\.7 \(release, \S+/\S+\)$")

    def test_outside_a_checkout(self):
        with tempfile.TemporaryDirectory() as d:
            shutil.copy(REPO / "fizz", d)
            code, out = version(str(Path(d, "fizz")), {"GIT_CEILING_DIRECTORIES": d})
        self.assertEqual(code, 0)
        self.assertRegex(out, r"^fizzbee unknown \(built from source, \S+/\S+\)$")

    def test_no_temp_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            code, _ = version(str(REPO / "fizz"), {"TMPDIR": tmp})
            self.assertEqual(code, 0)
            self.assertEqual(os.listdir(tmp), [])


if __name__ == "__main__":
    unittest.main()
