"""Tests for the FizzBee 2.0 rule that a multi-statement block whose nearest
stated modifier is parallel or oneof must state its own modifier."""
import contextlib
import io
import unittest

from parser.errors import FizzSyntaxError
from parser.parser import parse_file

HEADER = "action Init:\n    a = 0\n    b = 0\n\n"
# The first body line of an action written after HEADER.
FIRST = 6


def parse(code):
    with contextlib.redirect_stdout(io.StringIO()):
        return parse_file("test.fizz", code)


def action(body, modifier="atomic"):
    return HEADER + f"{modifier} action A:\n" + body


class Rejected(unittest.TestCase):
    def error(self, code):
        with self.assertRaises(FizzSyntaxError) as cm:
            parse(code)
        return str(cm.exception)

    def test_parallel_for_body(self):
        msg = self.error(action(
            "    parallel for i in [1, 2]:\n"
            "        a = i\n"
            "        b = i\n"))
        self.assertIn(f"Line {FIRST}: the body of this parallel for has 2 statements", msg)
        self.assertIn("each statement would run as its own branch", msg)
        for choice in ("serial:", "atomic:", "parallel:", "oneof:"):
            self.assertIn(choice, msg)

    def test_if_branch_under_parallel(self):
        msg = self.error(action(
            "    parallel:\n"
            "        if a == 0:\n"
            "            a = 1\n"
            "            b = 1\n"
            "        b = 2\n"))
        self.assertIn(f"Line {FIRST + 1}: the body of this if", msg)
        # The action's only statement is the parallel block, which the parser
        # merges into the action body.
        self.assertIn("inherits the parallel body of action A (line 5)", msg)

    def test_elif_and_else(self):
        msg = self.error(action(
            "    parallel:\n"
            "        if a == 0:\n"
            "            a = 1\n"
            "        elif a == 1:\n"
            "            a = 2\n"
            "            b = 2\n"
            "        else:\n"
            "            a = 3\n"
            "            b = 3\n"
            "        b = 4\n"))
        self.assertIn("the body of this elif", msg)
        self.assertIn("the body of this else", msg)
        self.assertNotIn("the body of this if ", msg)

    def test_for_and_while_inside_parallel(self):
        msg = self.error(action(
            "    parallel:\n"
            "        for i in [1, 2]:\n"
            "            a = i\n"
            "            b = i\n"
            "        while a < 0:\n"
            "            a = 1\n"
            "            b = 1\n"))
        self.assertIn("the body of this for has 2", msg)
        self.assertIn("the body of this while has 2", msg)

    def test_labeled_block(self):
        msg = self.error(action(
            "    parallel:\n"
            "        txn:\n"
            "            a = 1\n"
            "            b = 1\n"
            "        b = 2\n"))
        self.assertIn("the labeled block `txn:` has 2 statements", msg)

    def test_nested_deeper_without_modifier(self):
        # An if inside a for inside parallel: the nearest stated modifier is
        # still parallel. The for body itself has one statement and passes.
        msg = self.error(action(
            "    parallel for i in [1, 2]:\n"
            "        if i > 0:\n"
            "            a = i\n"
            "            b = i\n"))
        self.assertIn(f"Line {FIRST + 1}: the body of this if", msg)
        self.assertIn(f"inherits the parallel at line {FIRST}", msg)

    def test_oneof_block(self):
        # JP's example: the if body inherits oneof, so only one statement ran.
        # A lone oneof stays nested in the action's block, so the error names
        # the oneof's own line.
        msg = self.error(action(
            "    oneof:\n"
            "        if a == 0:\n"
            "            a = 0\n"
            "            b = 1\n"
            "        a = 2\n"))
        self.assertIn(f"Line {FIRST + 1}: the body of this if has 2 statements", msg)
        self.assertIn(f"inherits the oneof at line {FIRST}", msg)
        self.assertIn("only one of the statements would run", msg)

    def test_oneof_action(self):
        msg = self.error(action(
            "    if a == 0:\n"
            "        a = 1\n"
            "        b = 1\n"
            "    a = 2\n", modifier="oneof"))
        self.assertIn("the body of this if", msg)

    def test_parallel_action(self):
        msg = self.error(action(
            "    if a == 0:\n"
            "        a = 1\n"
            "        b = 1\n"
            "    b = 2\n", modifier="parallel"))
        self.assertIn("inherits the parallel body of action A (line 5)", msg)

    def test_serial_action_parallel_block(self):
        # The rule doesn't depend on the action's flow.
        self.error(action(
            "    parallel for i in [1, 2]:\n"
            "        a = i\n"
            "        b = i\n", modifier="serial"))

    def test_functions_and_roles(self):
        self.error(HEADER + "func F():\n    parallel for i in [1, 2]:\n        a = i\n        b = i\n")
        self.error(HEADER + "role R:\n    action A:\n        parallel for i in [1, 2]:\n            self.a = i\n            self.b = i\n")

    def test_names_the_inner_parallel_line(self):
        msg = self.error(action(
            "    a = 1\n"
            "    parallel:\n"
            "        if a == 0:\n"
            "            a = 1\n"
            "            b = 1\n"
            "        b = 2\n"))
        self.assertIn(f"inherits the parallel at line {FIRST + 1}", msg)

    def test_label_as_the_only_statement(self):
        # The parser merges a lone label into the block around it, which
        # then carries the label and the outer flow.
        msg = self.error(action(
            "    a = 0\n"
            "    parallel:\n"
            "        txn:\n"
            "            a = 1\n"
            "            b = 1\n"))
        self.assertIn("the labeled block `txn:` has 2 statements", msg)
        for modifier in ("parallel", "oneof"):
            with self.subTest(modifier=modifier):
                msg = self.error(action(
                    "    txn:\n"
                    "        a = 1\n"
                    "        b = 1\n", modifier=modifier))
                self.assertIn("the labeled block `txn:` has 2 statements", msg)

    def test_nested_labels_without_modifier(self):
        msg = self.error(action(
            "    parallel:\n"
            "        outer:\n"
            "            inner:\n"
            "                a = 1\n"
            "                b = 1\n"
            "        b = 2\n"))
        self.assertIn("the labeled block `inner:` has 2 statements", msg)

    def test_reports_every_block(self):
        msg = self.error(action(
            "    parallel for i in [1, 2]:\n"
            "        a = i\n"
            "        b = i\n"
            "    parallel for j in [1, 2]:\n"
            "        a = j\n"
            "        b = j\n"))
        self.assertIn(f"Line {FIRST}:", msg)
        self.assertIn(f"Line {FIRST + 3}:", msg)


class Accepted(unittest.TestCase):
    def ok(self, code):
        parse(code)

    def test_stated_modifiers(self):
        for modifier in ("serial", "atomic", "parallel", "oneof"):
            with self.subTest(modifier=modifier):
                self.ok(action(
                    "    parallel for i in [1, 2]:\n"
                    f"        {modifier}:\n"
                    "            a = i\n"
                    "            b = i\n"))

    def test_single_statement_bodies(self):
        self.ok(action(
            "    parallel for i in [1, 2]:\n"
            "        a = i\n"
            "    parallel:\n"
            "        if a == 0:\n"
            "            a = 1\n"
            "        b = 1\n"
            "    oneof:\n"
            "        if a == 0:\n"
            "            a = 1\n"
            "        a = 2\n"))

    def test_serial_or_atomic_resets_inheritance(self):
        # Inside a serial: or atomic: branch, nested blocks inherit as today.
        self.ok(action(
            "    parallel:\n"
            "        serial:\n"
            "            if a == 0:\n"
            "                a = 1\n"
            "                b = 1\n"
            "        atomic:\n"
            "            for i in [1, 2]:\n"
            "                a = i\n"
            "                b = i\n"))

    def test_plain_blocks_outside_parallel(self):
        self.ok(action(
            "    if a == 0:\n"
            "        a = 1\n"
            "        b = 1\n"
            "    for i in [1, 2]:\n"
            "        a = i\n"
            "        b = i\n", modifier="serial"))

    def test_stated_parallel_block_itself(self):
        # The parallel block's own statements are its branches.
        self.ok(action(
            "    parallel:\n"
            "        a = 1\n"
            "        b = 1\n"))

    def test_for_with_own_modifier_under_parallel(self):
        self.ok(action(
            "    parallel:\n"
            "        serial for i in [1, 2]:\n"
            "            a = i\n"
            "            b = i\n"
            "        b = 3\n"))

    def test_loops_with_own_modifier_reset_inheritance(self):
        self.ok(action(
            "    parallel:\n"
            "        atomic while a < 2:\n"
            "            if a == 0:\n"
            "                a = 1\n"
            "                b = 1\n"
            "            else:\n"
            "                a = 2\n"
            "                b = 2\n"
            "        serial for i in [1, 2]:\n"
            "            for j in [1, 2]:\n"
            "                a = j\n"
            "                b = j\n"))

    def test_label_as_body_of_serial_or_atomic(self):
        for modifier in ("serial", "atomic"):
            with self.subTest(modifier=modifier):
                self.ok(action(
                    "    txn:\n"
                    "        a = 1\n"
                    "        b = 1\n", modifier=modifier))

    def test_label_holding_a_modifier(self):
        # A label inherits the flow, so under oneof it holds an explicit
        # block; nested labels inside that block inherit from it.
        self.ok(action(
            "    oneof:\n"
            "        outer:\n"
            "            oneof:\n"
            "                inner:\n"
            "                    serial:\n"
            "                        a = 1\n"
            "                        b = 1\n"
            "                a = 2\n"
            "        a = 3\n"))

    def test_choice_assignment_under_parallel(self):
        # A oneof choice is a statement, not a block.
        self.ok(action(
            "    parallel for i in [1, 2]:\n"
            "        a = oneof [1, 2]\n"))


if __name__ == "__main__":
    unittest.main()
