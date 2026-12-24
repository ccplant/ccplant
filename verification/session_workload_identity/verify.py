"""Exhaustive finite model for WIF authorization and exclusive stock adoption."""

from collections import deque
from dataclasses import dataclass, replace
from itertools import product


@dataclass(frozen=True)
class State:
    revision: int = 0
    stock_revision: int = 0
    owner: int | None = None
    claim_revision: int | None = None
    published: bool = False
    stopped: bool = False


# Request scope and principal are authenticated independently of the tag.
REQUESTS = tuple(product(
    ("user", "team"), ("alice", "bob", "data"), ("a", "b", ""), ("", "data", "other")
))


def allowed(request, revision, ignore_resource_team=False):
    scope, principal, tag, resource_team = REQUESTS[request]
    if tag != "a":
        return False
    if resource_team and not ignore_resource_team:
        scope, principal = "team", resource_team
    if revision == 0:
        return scope == "user" and principal in ("alice", "bob")
    return (scope, principal) == ("team", "data")


def transitions(state, mutation):
    if state.revision == 0:
        # Changing policy fences new claims and publication. Running sessions
        # are stopped by a separate lifecycle transition.
        yield "update policy", replace(state, revision=1)
    if state.owner is None:
        yield "replace idle stock", replace(state, stock_revision=state.revision)
    if not state.published and not state.stopped:
        for request in range(len(REQUESTS)):
            if state.owner is not None and mutation != "overwrite claim":
                continue
            if state.stock_revision != state.revision and mutation != "accept stale stock":
                continue
            if allowed(request, state.revision, mutation == "ignore resource team") or mutation == "skip authorization":
                yield f"claim {REQUESTS[request]}", replace(
                    state, owner=request, claim_revision=state.revision
                )
        if state.owner is not None and (
            state.claim_revision == state.revision or mutation == "publish stale claim"
        ):
            yield "publish", replace(state, published=True)
    if state.published and not state.stopped:
        yield "stop", replace(state, stopped=True)
    if state.stopped and mutation == "recycle used pod":
        yield "return Pod to stock", State(state.revision, state.stock_revision)


def violation(before, after):
    if before.owner is not None and after.owner != before.owner:
        return "exclusive, permanent ownership"
    if after.owner is not None:
        if not allowed(after.owner, after.claim_revision):
            return "claim requires authorized scope, principal and tag"
        if after.claim_revision != after.stock_revision:
            return "claim requires the exact stock revision"
    if after.published and not before.published and (
        after.owner is None or after.claim_revision != after.revision
    ):
        return "publication requires a current authorized claim"
    return None


def check(mutation=""):
    initial = State()
    visited = {initial}
    pending = deque([(initial, ())])
    while pending:
        before, trace = pending.popleft()
        for action, after in transitions(before, mutation):
            path = (*trace, action)
            if failure := violation(before, after):
                return len(visited), (failure, path)
            if after not in visited:
                visited.add(after)
                pending.append((after, path))
    return len(visited), None


if __name__ == "__main__":
    count, failure = check()
    assert failure is None, failure
    print(f"Normal model: {count} reachable states")
    for mutation in (
        "skip authorization",
        "ignore resource team",
        "accept stale stock",
        "overwrite claim",
        "publish stale claim",
        "recycle used pod",
    ):
        _, failure = check(mutation)
        assert failure is not None, mutation
        print(f"{mutation}: {failure[0]} ({' -> '.join(failure[1])})")
