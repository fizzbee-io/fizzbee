"""Tests for parallel scoping (parallel_scope.py).

Each case is a small action. The checks are on what the parser records for
the model checker (Block.nonlocals, Block.shared_names) and on the parse
errors it reports. The model checker side, how branches then read and write
those names, is tested by tests/specs/parallel-scope.
"""
import contextlib
import io
import unittest

from parser.parser import parse_file

HEAD = "action Init:\n    out = 0\n\n"


def parse(body):
    with contextlib.redirect_stdout(io.StringIO()):
        return parse_file("test.fizz", HEAD + body)


def first_parallel(block):
    """The first parallel block or parallel for body, depth first."""
    if block.flow == 2:  # FLOW_PARALLEL
        return block
    for s in block.stmts:
        for b in (s.block, s.for_stmt.block if s.for_stmt.flow == 2 else None):
            if b is not None and b.ByteSize() > 0:
                if b is s.for_stmt.block:
                    return b
                found = first_parallel(b)
                if found is not None:
                    return found
    return None


def scope_of(body, action=1):
    f = parse(body)
    b = first_parallel(f.actions[action].block)
    return list(b.nonlocals), list(b.shared_names)


class SharedNames(unittest.TestCase):
    def test_assigned_before_is_shared(self):
        _, shared = scope_of(
            "action A:\n"
            "    acks = 0\n"
            "    parallel for n in range(2):\n"
            "        serial:\n"
            "            ok = n > 0\n"
            "            if ok:\n"
            "                acks += 1\n"
            "    out = acks\n")
        self.assertEqual(shared, ["acks"])

    def test_nonlocal_is_moved_and_shared(self):
        nonlocals, shared = scope_of(
            "action A:\n"
            "    parallel:\n"
            "        nonlocal x, y\n"
            "        x = 1\n"
            "        y = 2\n"
            "    out = x + y\n")
        self.assertEqual(nonlocals, ["x", "y"])
        self.assertEqual(shared, ["x", "y"])

    def test_nonlocal_lines_are_not_branches(self):
        f = parse(
            "action A:\n"
            "    parallel:\n"
            "        nonlocal x\n"
            "        nonlocal y\n"
            "        x = 1\n"
            "        y = 2\n")
        b = first_parallel(f.actions[1].block)
        self.assertEqual(len(b.stmts), 2)
        self.assertEqual(list(b.nonlocals), ["x", "y"])

    def test_temporaries_and_state_are_not_listed(self):
        _, shared = scope_of(
            "action A:\n"
            "    total = 0\n"
            "    parallel:\n"
            "        serial:\n"
            "            r = 1\n"
            "            out = r\n"
            "            total += r\n"
            "        serial:\n"
            "            r = 10\n"
            "            total += r\n")
        # out is a state variable: it is shared, but not a local.
        self.assertEqual(shared, ["total"])

    def test_parameters_are_shared(self):
        f = parse(
            "func F(v):\n"
            "    parallel:\n"
            "        v = 1\n"
            "        w = 2\n"
            "    return v\n"
            "action A:\n"
            "    r = F(0)\n")
        b = first_parallel(f.functions[0].block)
        self.assertEqual(list(b.shared_names), ["v"])

    def test_comprehension_names_are_not_assignments(self):
        _, shared = scope_of(
            "action A:\n"
            "    s = 0\n"
            "    parallel for n in range(2):\n"
            "        s = len([k for k in range(n)])\n"
            "    out = s\n")
        self.assertEqual(shared, ["s"])

    def test_atomic_context_keeps_old_meaning(self):
        # All locals are shared inside atomic: no error, nothing recorded.
        f = parse(
            "atomic action A:\n"
            "    parallel:\n"
            "        x = 1\n"
            "        y = 2\n"
            "    out = x + y\n")
        b = f.actions[1].block
        self.assertEqual(list(b.shared_names), [])


class Errors(unittest.TestCase):
    def assertParseError(self, body, *parts):
        with self.assertRaises(Exception) as cm:
            parse(body)
        msg = str(cm.exception)
        for p in parts:
            self.assertIn(p, msg)

    def test_private_read_after_block(self):
        self.assertParseError(
            "action A:\n"
            "    parallel:\n"
            "        x = 1\n"
            "        y = 2\n"
            "    out = x\n",
            "Line 8:", "x is assigned only inside the parallel branches at line 5",
            "`nonlocal x` as the first line of the parallel block")

    def test_private_read_after_loop(self):
        self.assertParseError(
            "action A:\n"
            "    parallel for n in range(2):\n"
            "        m = n\n"
            "    out = m\n",
            "m is assigned only inside", "the parallel for body")

    def test_loop_variable_after_loop(self):
        self.assertParseError(
            "action A:\n"
            "    parallel for n in range(2):\n"
            "        m = n\n"
            "    out = n\n",
            "n is the loop variable of the parallel for")

    def test_rebinding_after_block_is_fine(self):
        parse(
            "action A:\n"
            "    parallel:\n"
            "        x = 1\n"
            "        y = 2\n"
            "    x = 5\n"
            "    out = x\n")

    def test_nonlocal_elsewhere(self):
        self.assertParseError(
            "action A:\n"
            "    parallel:\n"
            "        x = 1\n"
            "        nonlocal x\n",
            "nonlocal is only allowed on the first lines")
        self.assertParseError(
            "action A:\n"
            "    nonlocal x\n"
            "    x = 1\n",
            "nonlocal is only allowed on the first lines")

    def test_bare_blocks(self):
        self.assertParseError(
            "action A:\n"
            "    parallel for n in range(2):\n"
            "        m = n\n"
            "        out = m\n",
            "no modifier")
        self.assertParseError(
            "action A:\n"
            "    parallel:\n"
            "        if out == 0:\n"
            "            out = 1\n"
            "            out = 2\n"
            "        out = 3\n",
            "no modifier")

    def test_leaving_a_branch(self):
        self.assertParseError(
            "action A:\n"
            "    parallel for i in range(2):\n"
            "        serial:\n"
            "            out = 1\n"
            "            if i == 0:\n"
            "                atomic:\n"
            "                    if out == 1:\n"
            "                        break\n",
            "break cannot leave a parallel branch")
        self.assertParseError(
            "action A:\n"
            "    while out < 3:\n"
            "        parallel:\n"
            "            serial:\n"
            "                out += 1\n"
            "                continue\n"
            "            out += 1\n",
            "continue cannot leave a parallel branch")
        self.assertParseError(
            "action A:\n"
            "    parallel:\n"
            "        serial:\n"
            "            out = 1\n"
            "            atomic:\n"
            "                return\n"
            "        out = 5\n",
            "return cannot leave a parallel branch")

    def test_loops_inside_a_branch_are_fine(self):
        parse(
            "action A:\n"
            "    parallel:\n"
            "        serial:\n"
            "            for j in range(3):\n"
            "                if j == 1:\n"
            "                    break\n"
            "            out += 10\n"
            "        out += 100\n")


if __name__ == "__main__":
    unittest.main()
