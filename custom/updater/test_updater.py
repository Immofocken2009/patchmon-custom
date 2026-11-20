import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(__file__))
import updater as u  # noqa: E402


def sh(*cmd, cwd=None):
    subprocess.run(cmd, cwd=cwd, check=True, capture_output=True,
                   env={**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
                        "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"})


class PlanTests(unittest.TestCase):
    UP = ["v2.1.7", "v2.1.8", "v2.1.9-rc1", "v2.2.0"]

    def test_stable_only_and_ordering(self):
        self.assertEqual(u.newest_stable(self.UP), "v2.2.0")
        self.assertEqual(u.newest_stable(["v2.9.0", "v2.10.0"]), "v2.10.0")
        self.assertIsNone(u.newest_stable(["v2.1.9-rc1", "latest"]))

    def test_newest_image_numeric(self):
        self.assertEqual(u.newest_image(["2.1.8-custom.9", "2.1.8-custom.10", "latest", "x"]), "2.1.8-custom.10")

    def test_full_when_new_upstream(self):
        p = u.plan("2.1.8-custom.3", self.UP, ["2.1.8-custom.3"])
        self.assertEqual((p["action"], p["target"]), ("full", "v2.2.0"))

    def test_deploy_when_image_for_new_upstream_exists(self):
        p = u.plan("2.1.8-custom.3", self.UP, ["2.1.8-custom.3", "2.2.0-custom.1"])
        self.assertEqual((p["action"], p["target"]), ("deploy", "2.2.0-custom.1"))

    def test_deploy_newer_build_same_base(self):
        p = u.plan("2.1.8-custom.2", ["v2.1.8"], ["2.1.8-custom.2", "2.1.8-custom.3"])
        self.assertEqual((p["action"], p["target"]), ("deploy", "2.1.8-custom.3"))

    def test_up_to_date(self):
        p = u.plan("2.1.8-custom.3", ["v2.1.8"], ["2.1.8-custom.3"])
        self.assertEqual(p["action"], "none")

    def test_never_older_base(self):
        # An older image must never be offered, even if it has a higher build number.
        p = u.plan("2.2.0-custom.1", ["v2.2.0"], ["2.1.8-custom.9", "2.2.0-custom.1"])
        self.assertEqual(p["action"], "none")

    def test_blocked_on_unknown_running_tag(self):
        self.assertEqual(u.plan("latest", ["v2.2.0"], [])["action"], "blocked")
        self.assertEqual(u.plan(None, ["v2.2.0"], [])["action"], "blocked")

    def test_tag_validation(self):
        for bad in ["2.1.8", "2.1.8-custom", "2.1.8-custom.1;rm", "v2.1.8-custom.1", "2.1.8-custom.-1", ""]:
            self.assertIsNone(u.parse_image_tag(bad), bad)
        self.assertEqual(u.parse_image_tag("2.1.8-custom.12"), ((2, 1, 8), 12))


class GitTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        r = self.d.name
        self.up = os.path.join(r, "up.git")
        self.origin = os.path.join(r, "origin.git")
        seed = os.path.join(r, "seed")
        sh("git", "init", "-q", "--bare", "-b", "main", self.up)
        sh("git", "init", "-q", "--bare", "-b", "main", self.origin)
        sh("git", "init", "-q", "-b", "main", seed)
        self.seed = seed

        def commit(path, text, msg):
            with open(os.path.join(seed, path), "w") as f:
                f.write(text)
            sh("git", "add", "-A", cwd=seed)
            sh("git", "commit", "-q", "-m", msg, cwd=seed)

        self.commit = commit
        commit("app.txt", "line1\nline2\nline3\n", "base")
        sh("git", "tag", "v1.0.0", cwd=seed)
        sh("git", "checkout", "-q", "-b", "custom/v1.0.0", cwd=seed)
        commit("custom.txt", "mine\n", "custom file")
        sh("git", "checkout", "-q", "main", cwd=seed)
        commit("app.txt", "line1\nline2\nline3\nline4\n", "upstream 1.1")
        sh("git", "tag", "v1.1.0", cwd=seed)
        sh("git", "push", "-q", self.up, "main", "--tags", cwd=seed)
        sh("git", "push", "-q", self.origin, "custom/v1.0.0", cwd=seed)
        self.repo = os.path.join(r, "work")
        sh("git", "clone", "-q", self.origin, self.repo)
        sh("git", "remote", "add", "upstream", self.up, cwd=self.repo)
        sh("git", "fetch", "-q", "--tags", "upstream", cwd=self.repo)
        sh("git", "fetch", "-q", "origin", cwd=self.repo)

    def tearDown(self):
        self.d.cleanup()

    def remote_has(self, ref):
        p = subprocess.run(["git", "ls-remote", self.origin, ref], capture_output=True, text=True)
        return bool(p.stdout.strip())

    def test_rebase_pushes_branch_and_tag(self):
        branch, ctag = u.rebase_series(self.repo, "v1.0.0", "v1.1.0")
        self.assertEqual((branch, ctag), ("custom/v1.1.0", "custom-1.1.0-1"))
        self.assertTrue(self.remote_has("refs/heads/custom/v1.1.0"))
        self.assertTrue(self.remote_has("refs/tags/custom-1.1.0-1"))
        out = subprocess.run(["git", "show", "refs/heads/custom/v1.1.0:app.txt"], cwd=self.repo, capture_output=True, text=True).stdout
        self.assertIn("line4", out)
        mine = subprocess.run(["git", "show", "refs/heads/custom/v1.1.0:custom.txt"], cwd=self.repo, capture_output=True, text=True).stdout
        self.assertEqual(mine, "mine\n")

    def test_resumable(self):
        u.rebase_series(self.repo, "v1.0.0", "v1.1.0")
        msgs = []
        u.rebase_series(self.repo, "v1.0.0", "v1.1.0", log=msgs.append)  # second run must not fail
        self.assertTrue(any("already" in m for m in msgs))

    def test_conflict_pushes_nothing(self):
        # The custom patch edits a line that upstream 1.2 also changes.
        sh("git", "checkout", "-q", "custom/v1.0.0", cwd=self.seed)
        self.commit("app.txt", "line1\nCUSTOM\nline3\n", "custom edit")
        sh("git", "push", "-q", self.origin, "custom/v1.0.0", cwd=self.seed)
        sh("git", "checkout", "-q", "main", cwd=self.seed)
        self.commit("app.txt", "line1\nUPSTREAM\nline3\nline4\n", "upstream edits same line")
        sh("git", "tag", "v1.2.0", cwd=self.seed)
        sh("git", "push", "-q", self.up, "main", "--tags", cwd=self.seed)
        sh("git", "fetch", "-q", "--tags", "upstream", cwd=self.repo)
        sh("git", "fetch", "-q", "origin", cwd=self.repo)
        with self.assertRaises(u.RebaseConflict) as cm:
            u.rebase_series(self.repo, "v1.0.0", "v1.2.0")
        self.assertIn("app.txt", cm.exception.files)
        self.assertFalse(self.remote_has("refs/heads/custom/v1.2.0"))
        self.assertFalse(self.remote_has("refs/tags/custom-1.2.0-1"))


class EnvTests(unittest.TestCase):
    def test_set_env_image_replaces_only_that_line(self):
        with tempfile.TemporaryDirectory() as d:
            u.write_text(os.path.join(d, ".env"), "A=1\nPATCHMON_SERVER_IMAGE=ghcr.io/x/y:2.1.8-custom.1\nB=2\n")
            old = u.CFG["compose_dir"]
            u.CFG["compose_dir"] = d
            try:
                self.assertEqual(u.running_image_tag(), "2.1.8-custom.1")
                u.set_env_image("2.1.8-custom.3")
                txt = u.read_text(os.path.join(d, ".env"))
            finally:
                u.CFG["compose_dir"] = old
            self.assertEqual(txt, "A=1\nPATCHMON_SERVER_IMAGE=%s:2.1.8-custom.3\nB=2\n" % u.CFG["image"])

    def test_deploy_refuses_invalid_and_older_tags(self):
        with self.assertRaises(RuntimeError):
            u.deploy("latest; rm -rf /", lambda m: None)
        with tempfile.TemporaryDirectory() as d:
            u.write_text(os.path.join(d, ".env"), "PATCHMON_SERVER_IMAGE=ghcr.io/x/y:2.2.0-custom.1\n")
            old = u.CFG["compose_dir"]
            u.CFG["compose_dir"] = d
            try:
                with self.assertRaises(RuntimeError) as cm:
                    u.deploy("2.1.8-custom.9", lambda m: None)
                self.assertIn("older", str(cm.exception))
            finally:
                u.CFG["compose_dir"] = old


if __name__ == "__main__":
    unittest.main()
