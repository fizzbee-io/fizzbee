"""Tests for the syntax removed in FizzBee 2.0: `x = any ...` and the
loop-like `oneof x in xs:` / `any x in xs:` blocks.

Each removed form must fail with a migration hint, and must never parse as
some other construct. `any` as Python's builtin must keep working.
"""
import contextlib
import io
import unittest

from google.protobuf.message import Message

import proto.fizz_ast_pb2 as ast
from parser.errors import FizzSyntaxError
from parser.parser import parse_file

HEADER = "action Init:\n    x = 0\n    xs = [1, 2]\n    d = {}\n\n"


def parse(code):
    with contextlib.redirect_stdout(io.StringIO()):
        return parse_file("test.fizz", code)


def parse_action(body, header=HEADER):
    return parse(header + "atomic action A:\n" + body)


def any_stmts(msg):
    if isinstance(msg, ast.AnyStmt):
        yield msg
    for field, value in msg.ListFields():
        if field.message_type is None:
            continue
        for v in ([value] if isinstance(value, Message) else value):
            yield from any_stmts(v)


class AnyAssignTest(unittest.TestCase):
    def error(self, body):
        with self.assertRaises(FizzSyntaxError) as cm:
            parse_action(body)
        return str(cm.exception)

    def test_any_collection(self):
        msg = self.error("    y = any xs\n")
        self.assertIn("Line 7:", msg)
        self.assertIn("removed in FizzBee 2.0", msg)
        self.assertIn("y = oneof xs", msg)

    def test_any_with_condition(self):
        msg = self.error("    y = any xs if y != x\n")
        self.assertIn("y = oneof xs if y != x", msg)

    def test_fair_any(self):
        msg = self.error("    y = fair any xs\n")
        self.assertIn("y = fair oneof xs", msg)
        self.assertNotIn("bool(any", msg)

    def test_any_call_suggests_builtin_too(self):
        # Before 2.0 this parsed as a choice among the tuple's items. It must
        # not silently become the builtin either.
        msg = self.error("    y = any([x > 0, x < 0])\n")
        self.assertIn("y = oneof ([x > 0, x < 0])", msg)
        self.assertIn("y = bool(any([x > 0, x < 0]))", msg)

    def test_field_and_index_targets(self):
        self.assertIn("d[x] = oneof xs", self.error("    d[x] = any xs\n"))
        role = "role R:\n    action Init:\n        self.ok = False\n    action A:\n        self.ok = any(xs)\n"
        with self.assertRaises(FizzSyntaxError) as cm:
            parse(HEADER + role)
        self.assertIn("self.ok = bool(any(xs))", str(cm.exception))

    def test_tuple_target(self):
        self.assertIn("a, b = oneof [(1, 2)]", self.error("    a, b = any [(1, 2)]\n"))

    def test_oneof_still_parses(self):
        stmts = list(any_stmts(parse_action("    y = oneof xs if y != x\n")))
        self.assertEqual(len(stmts), 1)
        self.assertEqual(stmts[0].py_expr, "xs")
        self.assertEqual(stmts[0].condition, "y != x")


class BuiltinAnyTest(unittest.TestCase):
    """`any` outside a choice assignment is Python's builtin."""

    def test_builtin_uses(self):
        file = parse_action(
            "    if any([v > 1 for v in xs]):\n"
            "        x = 1\n"
            "    y = bool(any(xs))\n"
            "    return any(xs)\n")
        self.assertEqual(list(any_stmts(file)), [])


class BlockChoiceTest(unittest.TestCase):
    def error(self, body):
        with self.assertRaises(FizzSyntaxError) as cm:
            parse_action(body)
        return str(cm.exception)

    def test_oneof_block(self):
        msg = self.error("    oneof y in xs:\n        x = y\n")
        self.assertIn("Line 7:", msg)
        self.assertIn("`oneof y in xs:` was removed in FizzBee 2.0", msg)
        # The hint separates a choice from iteration.
        self.assertIn("y = oneof xs", msg)
        self.assertIn("for y in xs:", msg)
        self.assertIn("not once per item", msg)
        self.assertIn("atomic:", msg)

    def test_any_block(self):
        msg = self.error("    any y in xs:\n        x = y\n")
        self.assertIn("`any y in xs:` was removed", msg)
        self.assertIn("y = oneof xs", msg)

    def test_fair_block_and_tuple_target(self):
        msg = self.error("    fair oneof a, b in [(1, 2)]:\n        x = a\n")
        self.assertIn("a, b = fair oneof [(1, 2)]", msg)

    def test_nested_in_serial_and_role(self):
        role = "role R:\n    action A:\n        serial:\n            oneof y in xs:\n                x = y\n"
        with self.assertRaises(FizzSyntaxError) as cm:
            parse(HEADER + role)
        self.assertIn("Line 9:", str(cm.exception))

    def test_plain_oneof_block_still_parses(self):
        file = parse_action("    oneof:\n        x = 1\n        x = 2\n")
        # A lone oneof stays nested in the atomic action's own block.
        body = file.actions[1].block
        self.assertEqual(body.flow, ast.Flow.FLOW_ATOMIC)
        self.assertEqual(len(body.stmts), 1)
        self.assertEqual(body.stmts[0].block.flow, ast.Flow.FLOW_ONEOF)

    def test_lone_oneof_keeps_serial_modifier(self):
        file = parse(HEADER + "serial action A:\n    oneof:\n        x = 1\n        x = 2\n")
        action = file.actions[1]
        self.assertEqual(action.flow, ast.Flow.FLOW_SERIAL)
        self.assertEqual(action.block.flow, ast.Flow.FLOW_SERIAL)
        self.assertEqual(len(action.block.stmts), 1)
        self.assertEqual(action.block.stmts[0].block.flow, ast.Flow.FLOW_ONEOF)


if __name__ == "__main__":
    unittest.main()
