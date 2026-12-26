"""The FizzBee 2.0 rule for blocks nested under parallel or oneof.

A block with more than one statement whose nearest stated modifier is
`parallel` or `oneof` must state its own modifier: serial:, atomic:, oneof: or
parallel:. That covers a branch directly under `parallel:` or `oneof:`, the
body of a `parallel for`, and an if, elif, else, for or while body (or a
labeled block) inside one of those that has no modifier of its own.

Before 2.0 such a block silently inherited the flow: `parallel for` with a
two-statement body ran the two statements as separate branches, and a
two-statement `if` body inside `oneof:` ran only one of them. Almost nobody
means either. Requiring the modifier now lets a later 2.x pick a default
without changing what any valid 2.0 spec means.

Blocks under serial: or atomic: inherit their flow as before. A
single-statement block needs no modifier. The rule holds in atomic actions
too: the nearest stated modifier is what counts, not the action's.
"""

import proto.fizz_ast_pb2 as ast
from parser.errors import FizzSyntaxError

UNKNOWN = ast.Flow.FLOW_UNKNOWN
PARALLEL = ast.Flow.FLOW_PARALLEL
ONEOF = ast.Flow.FLOW_ONEOF
# Flows whose nested blocks must state their own modifier.
SPLITTING = (PARALLEL, ONEOF)

FLOW_NAMES = {
    ast.Flow.FLOW_ATOMIC: "atomic",
    ast.Flow.FLOW_SERIAL: "serial",
    ast.Flow.FLOW_ONEOF: "oneof",
    ast.Flow.FLOW_PARALLEL: "parallel",
}


def _line(source_info):
    return source_info.start.line


class _Context:
    """The nearest stated flow, and where it was stated."""

    def __init__(self, flow, line, where=None):
        self.flow = flow
        self.line = line
        # How the error names the place that stated the flow.
        self.where = where or f"the {FLOW_NAMES.get(flow, '')} at line {line}"

    def child(self, flow, line):
        if flow == UNKNOWN:
            return self
        return _Context(flow, line)


def check_file(file_proto):
    """Raises FizzSyntaxError listing every bare multi-statement block whose
    nearest stated modifier is parallel or oneof. Returns None when there is none."""
    errors = []
    _check_container(file_proto, errors)
    for role in file_proto.roles:
        _check_container(role, errors)
    if errors:
        raise FizzSyntaxError("\n".join(errors))


def _check_container(container, errors):
    for action in container.actions:
        _check_callable(action, errors)
    for function in container.functions:
        _check_callable(function, errors)


def _check_callable(callable_proto, errors):
    # The body of an action or function always has a stated flow (the parser
    # fills in the default), so only its nested blocks can be bare.
    flow = callable_proto.block.flow or callable_proto.flow
    line = _line(callable_proto.source_info)
    # A body that is a single flow block (`action A:` then `parallel:`) is
    # merged into the action's own block, so only the action's line is known.
    kind = "action" if isinstance(callable_proto, ast.Action) else "function"
    where = f"the {FLOW_NAMES.get(flow, '')} body of {kind} {callable_proto.name} (line {line})"
    ctx = _Context(flow, line, where)
    block = callable_proto.block
    if block.labels:
        # A body that is a single labeled block is merged into the action's
        # block too, so the label carries the action's flow.
        _check_block(block, ctx, f"the labeled block `{block.labels[0]}:`", line, errors)
        return
    _check_stmts(block, ctx, errors)


def _check_block(block, ctx, what, line, errors):
    """block: a nested block. ctx: the nearest stated flow outside it.
    what and line describe where the block is, for the error."""
    if block.flow == UNKNOWN:
        inherited = ctx
    elif block.labels:
        # A label always inherits its flow. When it is the only statement of
        # a flow block (`parallel:` then `txn:`), the parser merges the two
        # into one block that carries the label and the outer flow.
        inherited = _Context(block.flow, line)
    else:
        inherited = None
    if inherited is not None and inherited.flow in SPLITTING and len(block.stmts) > 1:
        if inherited.flow == PARALLEL:
            effect = "each statement would run as its own branch"
        else:
            effect = "only one of the statements would run"
        if inherited.line == line:
            why = effect
        else:
            why = f"it inherits {inherited.where}, and {effect}"
        errors.append(
            f"Line {line}: {what} has {len(block.stmts)} statements and no modifier, so {why}.\n"
            f"  In FizzBee 2.0 such a block must say how its statements run: put them under "
            f"serial: (one after another), atomic: (as one step), "
            f"parallel: (each its own branch) or oneof: (only one of them runs)."
        )
    _check_stmts(block, ctx.child(block.flow, line), errors)


def _check_stmts(block, ctx, errors):
    for stmt in block.stmts:
        _check_stmt(stmt, ctx, errors)


def _check_stmt(stmt, ctx, errors):
    line = _line(stmt.source_info)
    if stmt.HasField("block"):
        if stmt.block.labels:
            what = f"the labeled block `{stmt.block.labels[0]}:`"
        else:
            what = "this block"
        _check_block(stmt.block, ctx, what, line, errors)
    elif stmt.HasField("if_stmt"):
        for i, branch in enumerate(stmt.if_stmt.branches):
            if i == 0:
                what = "the body of this if"
            elif i == len(stmt.if_stmt.branches) - 1 and branch.condition == "True":
                # The parser stores else as a last branch with condition True.
                what = "the body of this else"
            else:
                what = "the body of this elif"
            branch_line = _line(branch.source_info) or line
            _check_block(branch.block, ctx, what, branch_line, errors)
    elif stmt.HasField("for_stmt"):
        inner = ctx.child(stmt.for_stmt.flow, line)
        if stmt.for_stmt.flow == PARALLEL:
            what = "the body of this parallel for"
        else:
            what = "the body of this for"
        _check_block(stmt.for_stmt.block, inner, what, line, errors)
    elif stmt.HasField("while_stmt"):
        inner = ctx.child(stmt.while_stmt.flow, line)
        _check_block(stmt.while_stmt.block, inner, "the body of this while", line, errors)
