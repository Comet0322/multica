import json
from pathlib import Path
import tempfile
import unittest

import measure


class Measurement(unittest.TestCase):
    def test_distinct_set_delta(self):
        repeated = [{"github_advisory_id": "A"}, {"github_advisory_id": "A"}, {"github_advisory_id": "B"}]
        delta = measure.compare(measure.ids(repeated), {"B", "C"})
        self.assertEqual(delta, {"before": ["A", "B"], "after": ["B", "C"],
                                 "added": ["C"], "removed": ["A"]})

    def test_empty_or_malformed_advisory_id_is_rejected(self):
        for invalid in ("", "unsafe\nvalue"):
            with self.assertRaises(measure.Blocked):
                measure.compare({invalid}, set())

    def test_unsupported_catalog_entries_are_reported_individually(self):
        with tempfile.TemporaryDirectory() as work:
            repo = Path(work)
            (repo / measure.WORKSPACE).write_text("catalog: {}\n")
            catalog = {"alpha": {"specifier": "^0.1.0", "version": "0.1.0"},
                       "beta": {"specifier": "^1.0.0", "version": "1.0.0"}}
            lock = json.dumps({"catalogs": {"default": catalog}})
            (repo / measure.LOCK).write_text(lock)
            audit = [{"module_name": name, "github_advisory_id": "GHSA-1234-abcd-test",
                      "patched_versions": ">=2.0.0", "findings": [{"version": version}]}
                     for name, version in [("alpha", "0.1.0"), ("beta", "1.0.0"), ("other", "1.0.0")]]
            result = {}
            measure.catalog_pass(repo, audit, result)
            self.assertEqual({k: v["reason"] for k, v in result["packages"].items()},
                             {"alpha": "unsupported semver", "beta": "incompatible fix",
                              "other": "outside default catalog"})
            self.assertEqual((repo / measure.LOCK).read_text(), lock)
