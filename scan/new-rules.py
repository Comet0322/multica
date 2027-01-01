#!/usr/bin/env python3
"""List Semgrep / gosec rules in a scan that are not in the accepted-rules file.

Usage: new-rules.py <scan output dir> <accepted-rules file>
Accepted file: one `tool:rule` per line, `# reason` after it.
Exits 1 when there are new rules, 0 otherwise.
"""
import collections
import json
import sys

out, accepted = sys.argv[1], sys.argv[2]
ok = {line.split('#')[0].strip() for line in open(accepted)} - {''}
hits = collections.defaultdict(list)
for r in json.load(open(f'{out}/semgrep.json'))['results']:
    hits['semgrep:' + r['check_id'].split('.')[-1]].append(f"{r['path']}:{r['start']['line']}")
for i in json.load(open(f'{out}/gosec.json'))['Issues']:
    hits['gosec:' + i['rule_id']].append(f"{i['file'].split('/snap/')[-1]}:{i['line']}")

new = sorted(k for k in hits if k not in ok)
for k in new:
    print(f'{k}  ({len(hits[k])})')
    for h in hits[k][:10]:
        print('   ', h)
print(f'{len(new)} new rule(s)' if new else 'no new rules')
sys.exit(1 if new else 0)
