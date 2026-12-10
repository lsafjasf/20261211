import unittest

from file_catalog_migration.paths import (
    InvalidPath,
    canonicalize,
    join_path,
    split_path,
    validate_projection,
)


class PathRuleTests(unittest.TestCase):
    def test_canonicalizes_lexical_path(self):
        self.assertEqual(
            canonicalize("/data/tenants//t1/./projects/p1//file.dat"),
            "/data/tenants/t1/projects/p1/file.dat",
        )
        self.assertEqual(canonicalize("/"), "/")

    def test_rejects_relative_and_nul(self):
        for bad in ("data/relative/file.dat", "", "..", "/data/\x00/file"):
            with self.assertRaises(InvalidPath):
                canonicalize(bad)
        with self.assertRaises(InvalidPath):
            canonicalize("/data/../../etc/passwd")

    def test_root_file_parent(self):
        parent, name = split_path("/root-file.dat")
        self.assertEqual(parent, "/")
        self.assertEqual(name, "root-file.dat")
        self.assertEqual(join_path("/", "root-file.dat"), "/root-file.dat")

    def test_split_derives_parent_and_name(self):
        parent, name = split_path("/data/a/b/c.dat")
        self.assertEqual(parent, "/data/a/b")
        self.assertEqual(name, "c.dat")
        self.assertEqual(join_path(parent, name), "/data/a/b/c.dat")

    def test_validate_stored_projection(self):
        validate_projection("/data/a/b.dat", "/data/a", "b.dat")
        with self.assertRaises(InvalidPath):
            validate_projection("/data/a/b.dat", "/data/wrong", "b.dat")
        with self.assertRaises(InvalidPath):
            validate_projection("/data/a/b.dat", "/data/a", "wrong.dat")


if __name__ == "__main__":
    unittest.main()
