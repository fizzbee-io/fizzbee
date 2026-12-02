import contextlib
import io
import unittest

from parser.parser import EmptySpecError, parse_file


class ParseFileTest(unittest.TestCase):
    def test_no_statements(self):
        inputs = (
            "",
            "\n",
            " \t ",
            "# todo",
            "# todo\n",
            "---\noptions:\n  max_actions: 2\n---\n",
        )
        for content in inputs:
            with self.subTest(content=content), contextlib.redirect_stdout(io.StringIO()):
                with self.assertRaisesRegex(
                    EmptySpecError, r"^empty\.fizz: no FizzBee statements found$"
                ):
                    parse_file("empty.fizz", content)

    def test_front_matter_before_action(self):
        yaml = "options:\n  max_actions: 2\n"
        content = f"---\n{yaml}---\naction Init:\n    x = 0\n"
        with contextlib.redirect_stdout(io.StringIO()):
            spec = parse_file("example.fizz", content)
        self.assertEqual(spec.front_matter.yaml.strip(), yaml.strip())
        self.assertEqual([action.name for action in spec.actions], ["Init"])


if __name__ == "__main__":
    unittest.main()
