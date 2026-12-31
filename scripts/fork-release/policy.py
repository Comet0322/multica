"""Only emit package coordinates, policy reason and retry date, never raw install logs."""
from datetime import datetime, timedelta
from pathlib import Path
import re


def retry(date):
    return (datetime.fromisoformat(date.replace("Z", "+00:00")) + timedelta(days=7)).isoformat()


def diagnostics(log):
    for code in sorted(set(re.findall(r"ERR_PNPM_[A-Z_]+", log))):
        yield code
    for total in re.findall(r"(\d+) lockfile entries failed verification", log):
        yield total + " locked entries failed policy. Review all entries locally before updating pins."
    for package in re.findall(r"^ +([@a-zA-Z0-9./_-]+@[0-9.a-zA-Z_-]+) High-risk trust downgrade", log, re.M):
        yield package + " requires provenance review"
    for date in re.findall(r"released (\d{4}-\d\d-\d\dT[0-9:.+-]+Z?)", log):
        yield "Earliest age retry " + retry(date)


if __name__ == "__main__":
    print("Lockfile rejected. Inspect local policy.log and regenerate a reviewed patch.")
    print(*diagnostics(Path("policy.log").read_text()), sep="\n")
