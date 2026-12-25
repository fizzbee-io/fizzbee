"""Errors, with migration hints, for syntax removed in FizzBee 2.0.

The grammar still matches the removed forms, so each one fails with a message
that says what to write instead, and none of them can parse as another
construct.
"""


def block_choice_error(line, keyword, fairness, targets, collection):
    """`oneof x in xs:` or `any x in xs:`, the loop-like choice block."""
    fair = f"{fairness} " if fairness else ""
    return (
        f"Line {line}: `{fair}{keyword} {targets} in {collection}:` was removed in FizzBee 2.0.\n"
        f"  It chose one {targets} from {collection} and ran the body once with it, not once per item.\n"
        f"  To choose one value, write the choice as an assignment and dedent the body under it:\n"
        f"      {targets} = {fair}oneof {collection}\n"
        f"      ...body...\n"
        f"  Use `{targets} = {fair}oneof {collection} if <condition>` to choose only among values that qualify.\n"
        f"  In a serial block, put the choice and the body under atomic: if they must run as one step.\n"
        f"  To run the body once for every item instead, use a loop:\n"
        f"      for {targets} in {collection}:"
    )


def any_assign_error(line, targets, fairness, rest):
    """`x = any xs`, the removed alias of `x = oneof xs`."""
    fair = f"{fairness} " if fairness else ""
    msg = (
        f"Line {line}: `{targets} = {fair}any ...` was removed in FizzBee 2.0. "
        f"`any` is now only Python's builtin any().\n"
        f"  To choose one value, write:\n"
        f"      {targets} = {fair}oneof {rest}"
    )
    if not fairness and rest.startswith("("):
        msg += (
            f"\n  To call the builtin any() and assign True or False, write:\n"
            f"      {targets} = bool(any{rest})"
        )
    return msg
