"""Just enough npm range matching to ask whether a declared range admits a version."""
import re


def parse(v):
    m = re.match(r"^v?(\d+)(?:\.(\d+|x|\*))?(?:\.(\d+|x|\*))?(-[0-9A-Za-z.-]+)?", v.strip())
    if not m:
        return None
    nums = []
    for part in m.groups()[:3]:
        if part is None or part in "x*":
            break
        nums.append(int(part))
    return nums, m.group(4)


def key(v):
    nums, pre = parse(v)
    return tuple(nums + [0] * (3 - len(nums))) + ((0, pre) if pre else (1, ""))


def _bounds(token):
    """Turn one comparator into [(op, key)] pairs."""
    m = re.match(r"^(\^|~|>=|<=|>|<|=)?\s*(.*)$", token)
    op, body = m.group(1) or "", m.group(2)
    if body in ("", "*", "x", "latest"):
        return []
    parsed = parse(body)
    if not parsed:
        raise ValueError(token)
    nums, pre = parsed
    low = tuple(nums + [0] * (3 - len(nums))) + ((0, pre) if pre else (1, ""))

    def bump(i):
        top = (nums + [0] * 3)[:i + 1]
        top[i] += 1
        return tuple(top + [0] * (2 - i)) + (0, "")

    if op == "^":
        i = 0
        while i < len(nums) - 1 and nums[i] == 0:
            i += 1
        return [(">=", low), ("<", bump(i))]
    if op == "~":
        return [(">=", low), ("<", bump(min(1, len(nums) - 1)))]
    if op in (">=", "<"):
        return [(op, low)]
    partial = len(nums) < 3
    if op == ">":
        return [(">=", bump(len(nums) - 1))] if partial else [(">", low)]
    if op == "<=":
        return [("<", bump(len(nums) - 1))] if partial else [("<=", low)]
    return [(">=", low), ("<", bump(len(nums) - 1))] if partial else [("==", low)]


def satisfies(version, spec):
    spec = spec.strip()
    if spec.startswith("npm:"):
        spec = spec.rsplit("@", 1)[-1]
    v = key(version)
    for alternative in spec.split("||"):
        alternative = re.sub(r"(>=|<=|>|<|=|\^|~)\s+", r"\1", alternative.strip())
        hyphen = re.match(r"^(\S+)\s+-\s+(\S+)$", alternative)
        tokens = [">=" + hyphen.group(1), "<=" + hyphen.group(2)] if hyphen else alternative.split()
        try:
            bounds = [b for t in tokens for b in _bounds(t)]
        except ValueError:
            continue
        ok = all({">=": v >= k, ">": v > k, "<": v < k, "<=": v <= k, "==": v == k}[op] for op, k in bounds)
        if ok and (v[3] == 1 or any(k[:3] == v[:3] and k[3] == 0 for _, k in bounds)):
            return True
    return False
