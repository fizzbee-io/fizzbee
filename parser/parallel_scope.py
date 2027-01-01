"""Scoping and static checks for parallel blocks (FizzBee 2.0).

Outside an atomic context each branch of a parallel block, and each
element of a parallel for, runs as a thread of its own. Locals follow one
rule:

  - A name the enclosing action or function assigns before the block
    (parameters included) is shared with the branches.
  - So is a name listed on the block's leading `nonlocal` lines.
  - Any other name a branch assigns is private to that branch, and so is the
    loop variable of a parallel for.

annotate() runs after the whole file is parsed. For every parallel block
it moves the leading `nonlocal` lines to Block.nonlocals and records the
shared names its branches assign in Block.shared_names, which the model
checker reads when it forks. It also reports, as parse errors:

  - `nonlocal` anywhere other than the first lines of a parallel block.
  - A private name read after the block, with the fix (`nonlocal`).
  - break, continue or return that would leave a branch.

A block of more than one statement under parallel without a modifier is
reported by block_modifier.py.

Inside an atomic context a parallel block keeps its pre-2.0 meaning: the
branches run whole, one after another, in one thread, and every local is
shared, so only the `nonlocal` lines are moved there.

The analysis is textual, like Python's: "before the block" means an
assignment that comes earlier in the source of the same action or function.
"""

import ast as pyast
import re
import textwrap

import proto.fizz_ast_pb2 as ast
from parser.errors import FizzSyntaxError


def _line(msg):
    try:
        return msg.source_info.start.line
    except AttributeError:
        return 0


def _error(line, text):
    raise FizzSyntaxError(f"Line {line}: {text}")


_COMPREHENSIONS = (pyast.ListComp, pyast.SetComp, pyast.DictComp, pyast.GeneratorExp)


def _target_names(node, out):
    if isinstance(node, pyast.Name):
        out.add(node.id)
    elif isinstance(node, (pyast.Tuple, pyast.List)):
        for e in node.elts:
            _target_names(e, out)
    elif isinstance(node, pyast.Starred):
        _target_names(node.value, out)


def _py_names(code, mode):
    """Returns (assigned, read) names of Starlark code, or None if Python
    cannot parse it. Names local to a comprehension or lambda are left out."""
    try:
        tree = pyast.parse(textwrap.dedent(code).strip(), mode=mode)
    except SyntaxError:
        return None
    stores, loads = set(), set()

    def visit(node, local):
        if isinstance(node, _COMPREHENSIONS):
            inner = set(local)
            for g in node.generators:
                _target_names(g.target, inner)
            for child in pyast.iter_child_nodes(node):
                visit(child, inner)
            return
        if isinstance(node, pyast.Lambda):
            inner = set(local)
            for a in node.args.args + node.args.kwonlyargs:
                inner.add(a.arg)
            visit(node.body, inner)
            return
        if isinstance(node, pyast.Name):
            if node.id in local:
                return
            if isinstance(node.ctx, pyast.Store):
                stores.add(node.id)
            elif isinstance(node.ctx, pyast.Load):
                loads.add(node.id)
            return
        if isinstance(node, pyast.AugAssign):
            # x += 1 reads x too.
            _target_names(node.target, loads)
        for child in pyast.iter_child_nodes(node):
            visit(child, local)

    visit(tree, frozenset())
    return stores, loads


_SIMPLE_ASSIGN = re.compile(r"^\s*([A-Za-z_]\w*)\s*(?:[-+*/%&|^]|//|\*\*|<<|>>)?=(?!=)")


def _stmt_names(code):
    names = _py_names(code, "exec")
    if names is not None:
        return names
    m = _SIMPLE_ASSIGN.match(code)
    return ({m.group(1)} if m else set()), set()


def _expr_reads(code):
    if not code:
        return set()
    names = _py_names(code, "eval")
    return names[1] if names is not None else set()


def _is_nonlocal(stmt):
    return stmt.HasField("py_stmt") and stmt.py_stmt.code.startswith("nonlocal ")


def _nonlocal_names(stmt):
    return [n.strip() for n in stmt.py_stmt.code[len("nonlocal "):].split(",") if n.strip()]


class _Ctx:
    """What one walk over the statements of a def (or of one branch) knows."""

    def __init__(self, bound, atomic, in_branch=False):
        self.bound = set(bound)    # names assigned so far, in source order
        self.private = {}          # name -> (line, kind) of the parallel construct that made it private
        self.assigned = set()      # names this walk assigns (shared ones only, past a nested parallel)
        self.atomic = atomic
        self.in_branch = in_branch
        self.loop_depth = 0        # loops entered since the branch started
        self.stmt_line = 0         # line of the statement whose block is walked next

    def child_branch(self, extra_bound):
        c = _Ctx(self.bound | set(extra_bound), self.atomic, in_branch=True)
        c.private = dict(self.private)
        return c

    def read(self, names, line):
        for n in sorted(names):
            if n in self.private and n not in self.bound:
                at, kind = self.private[n]
                if kind == "loopvar":
                    _error(line, (
                        f"{n} is the loop variable of the parallel for at line {at}: each branch has its own {n}, "
                        f"and it is not visible after the loop."))
                where = "the parallel for body" if kind == "for" else "the parallel block"
                _error(line, (
                    f"{n} is assigned only inside the parallel branches at line {at}, so each branch has its own {n} "
                    f"and it is not visible after them. Add `nonlocal {n}` as the first line of {where} to share it."))

    def write(self, names):
        for n in names:
            self.bound.add(n)
            self.private.pop(n, None)
            self.assigned.add(n)


class _Walker:
    def __init__(self, globals_):
        self.globals = globals_    # state variables and top-level names: never private

    # -- nonlocal lines -------------------------------------------------

    def strip_nonlocals(self, block, allowed):
        """Moves the leading nonlocal lines of a parallel block (allowed) to
        block.nonlocals and rejects nonlocal anywhere else, recursively."""
        if allowed:
            while len(block.stmts) > 0 and _is_nonlocal(block.stmts[0]):
                block.nonlocals.extend(_nonlocal_names(block.stmts[0]))
                del block.stmts[0]
        for stmt in block.stmts:
            if _is_nonlocal(stmt):
                _error(_line(stmt), "nonlocal is only allowed on the first lines of a parallel block "
                                    "or of the body of a parallel for")
            self.strip_stmt(stmt)

    def strip_stmt(self, stmt):
        if stmt.HasField("block"):
            self.strip_nonlocals(stmt.block, stmt.block.flow == ast.Flow.FLOW_PARALLEL)
        if stmt.HasField("if_stmt"):
            for b in stmt.if_stmt.branches:
                self.strip_nonlocals(b.block, False)
        if stmt.HasField("for_stmt"):
            self.strip_nonlocals(stmt.for_stmt.block, stmt.for_stmt.flow == ast.Flow.FLOW_PARALLEL)
        if stmt.HasField("while_stmt"):
            self.strip_nonlocals(stmt.while_stmt.block, False)
        if stmt.HasField("any_stmt") and stmt.any_stmt.HasField("block"):
            self.strip_nonlocals(stmt.any_stmt.block, False)

    # -- scoping --------------------------------------------------------

    def walk_def(self, d, params):
        atomic = d.flow == ast.Flow.FLOW_ATOMIC
        ctx = _Ctx(set(params) | {"self"}, atomic)
        self.walk_block(d.block, ctx)

    def walk_block(self, block, ctx):
        # A bare block of several statements under parallel is reported by
        # block_modifier.py, which runs before this.
        if block.flow == ast.Flow.FLOW_UNKNOWN:
            self.walk_stmts(block.stmts, ctx)
            return
        saved = ctx.atomic
        if block.flow == ast.Flow.FLOW_ATOMIC:
            ctx.atomic = True
            self.walk_stmts(block.stmts, ctx)
        elif block.flow == ast.Flow.FLOW_PARALLEL and not ctx.atomic:
            self.walk_parallel(block, [(s, ()) for s in block.stmts], ctx, ctx.stmt_line or _line(block), "block")
        else:
            self.walk_stmts(block.stmts, ctx)
        ctx.atomic = saved

    def walk_stmts(self, stmts, ctx):
        for stmt in stmts:
            self.walk_stmt(stmt, ctx)

    def walk_parallel(self, block, branches, ctx, line, kind):
        """branches: (statement or block, private names) per branch. block
        holds nonlocals and gets shared_names."""
        shared = ctx.bound | set(block.nonlocals)
        assigned_any = set()
        privates = set()
        for item, own in branches:
            b = ctx.child_branch(set(block.nonlocals))
            b.private = {k: v for k, v in b.private.items() if k not in own}
            b.bound -= set(own)
            b.write(own)
            if isinstance(item, ast.Block):
                self.walk_block(item, b)
            else:
                self.walk_stmt(item, b)
            for n in b.assigned:
                if n in own:
                    privates.add(n)
                elif n in shared or n in self.globals:
                    assigned_any.add(n)
                else:
                    privates.add(n)
        del block.shared_names[:]
        block.shared_names.extend(sorted(n for n in assigned_any if n not in self.globals))
        ctx.write(assigned_any)
        loop_vars = set(own for _, owns in branches for own in owns)
        for n in privates - assigned_any:
            if n not in ctx.bound and n not in self.globals:
                ctx.private[n] = (line, "loopvar" if n in loop_vars else kind)

    def walk_stmt(self, stmt, ctx):
        line = _line(stmt)
        if stmt.HasField("py_stmt"):
            stores, loads = _stmt_names(stmt.py_stmt.code)
            ctx.read(loads, line)
            ctx.write(stores)
        elif stmt.HasField("block"):
            ctx.stmt_line = line
            self.walk_block(stmt.block, ctx)
        elif stmt.HasField("if_stmt"):
            for br in stmt.if_stmt.branches:
                ctx.read(_expr_reads(br.condition), _line(br) or line)
                self.walk_block(br.block, ctx)
        elif stmt.HasField("for_stmt"):
            f = stmt.for_stmt
            ctx.read(_expr_reads(f.py_expr), line)
            if f.flow == ast.Flow.FLOW_PARALLEL and not ctx.atomic:
                self.walk_parallel(f.block, [(f.block, tuple(f.loop_vars))], ctx, line, "for")
            else:
                ctx.write(f.loop_vars)
                ctx.loop_depth += 1
                self.walk_block(f.block, ctx)
                ctx.loop_depth -= 1
        elif stmt.HasField("while_stmt"):
            ctx.read(_expr_reads(stmt.while_stmt.py_expr), line)
            ctx.loop_depth += 1
            self.walk_block(stmt.while_stmt.block, ctx)
            ctx.loop_depth -= 1
        elif stmt.HasField("any_stmt"):
            a = stmt.any_stmt
            ctx.read(_expr_reads(a.py_expr), line)
            if a.target_kind in (ast.AnyTargetKind.ANY_TARGET_KIND_NAME, ast.AnyTargetKind.ANY_TARGET_KIND_UNKNOWN):
                if a.condition:
                    ctx.read(_expr_reads(a.condition) - set(a.loop_vars), line)
                ctx.write(a.loop_vars)
            else:
                for v in a.loop_vars:
                    ctx.read(_expr_reads(v), line)
                if a.condition:
                    ctx.read(_expr_reads(a.condition), line)
            if a.HasField("block"):
                self.walk_block(a.block, ctx)
        elif stmt.HasField("call_stmt"):
            c = stmt.call_stmt
            if c.receiver:
                ctx.read({c.receiver.split(".")[0]}, line)
            for arg in c.args:
                ctx.read(_expr_reads(arg.py_expr), line)
            ctx.write(v for v in c.vars if re.fullmatch(r"[A-Za-z_]\w*", v))
        elif stmt.HasField("return_stmt"):
            if ctx.in_branch:
                _error(line, "return cannot leave a parallel branch in FizzBee 2.0. "
                             "Set a variable and test it after the parallel block, or move the return into a function.")
            ctx.read(_expr_reads(stmt.return_stmt.py_expr), line)
        elif stmt.HasField("require_stmt"):
            ctx.read(_expr_reads(stmt.require_stmt.condition), line)
        elif stmt.HasField("break_stmt") or stmt.HasField("continue_stmt"):
            if ctx.in_branch and ctx.loop_depth == 0:
                what = "break" if stmt.HasField("break_stmt") else "continue"
                _error(line, f"{what} cannot leave a parallel branch in FizzBee 2.0: its loop is outside the branch. "
                             "Set a variable and test it in the branch, or after the parallel block.")


def _assigned_anywhere(block, out):
    for stmt in block.stmts:
        if stmt.HasField("py_stmt"):
            out |= _stmt_names(stmt.py_stmt.code)[0]
        for field in ("block",):
            if stmt.HasField(field):
                _assigned_anywhere(stmt.block, out)
        if stmt.HasField("if_stmt"):
            for b in stmt.if_stmt.branches:
                _assigned_anywhere(b.block, out)
        if stmt.HasField("for_stmt"):
            _assigned_anywhere(stmt.for_stmt.block, out)
        if stmt.HasField("while_stmt"):
            _assigned_anywhere(stmt.while_stmt.block, out)
        if stmt.HasField("any_stmt"):
            out |= set(stmt.any_stmt.loop_vars)
            if stmt.any_stmt.HasField("block"):
                _assigned_anywhere(stmt.any_stmt.block, out)
        if stmt.HasField("call_stmt"):
            out |= set(stmt.call_stmt.vars)


def _defs(file):
    for a in file.actions:
        yield a, ()
    for f in file.functions:
        yield f, [p.name for p in f.params]
    for r in file.roles:
        for a in r.actions:
            yield a, ()
        for f in r.functions:
            yield f, [p.name for p in f.params]


def strip_nonlocals(file):
    """Moves each parallel block's leading nonlocal lines to Block.nonlocals,
    and rejects nonlocal anywhere else. Runs before block_modifier.check_file,
    so the declarations do not count as statements of the block."""
    w = _Walker(set())
    for d, _ in _defs(file):
        w.strip_nonlocals(d.block, d.block.flow == ast.Flow.FLOW_PARALLEL)


def annotate(file):
    """Records Block.shared_names and reports the scoping and branch-exit
    errors. Runs after strip_nonlocals and block_modifier.check_file."""
    globals_ = set()
    for stmt in file.stmts:
        if stmt.HasField("py_stmt"):
            globals_ |= _stmt_names(stmt.py_stmt.code)[0]
    for a in file.actions:
        if a.name == "Init":
            _assigned_anywhere(a.block, globals_)
    w = _Walker(globals_)
    for d, params in _defs(file):
        w.walk_def(d, params)
