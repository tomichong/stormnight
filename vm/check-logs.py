#!/usr/bin/env python3
"""Check retained Compose logs for known synthetic bank inputs and runtime secrets.

Print labels only: log contents, bank values, and secrets never reach stdout.
This is a regression scan of known fixtures, not proof for arbitrary inputs.
"""
import os
from pathlib import Path
import subprocess
import sys

root = Path(__file__).resolve().parent.parent
project = os.environ.get('COMPOSE_PROJECT_NAME', 'stormnight')
needles = {
    'fixture BSB without separator': '062000',
    'fixture BSB with separator': '062-000',
    'updated BSB and short fixture account number': '123456',
    'fixture account number': '00123456',
    'updated fixture account number': '987654321',
}
master = root / '.devcontainer/mm.runtime.env'
if not master.exists():
    raise SystemExit('Runtime secrets file missing; cannot check secret leakage')
for line in master.read_text().splitlines():
    key, separator, value = line.partition('=')
    if separator and value:
        needles['runtime secret ' + key] = value
result = subprocess.run(
    ['docker', 'compose', '-p', project, '-f', str(root / '.devcontainer/money-module-docker-compose.yml'),
     'logs', '--no-color'], capture_output=True, text=True,
)
if result.returncode:
    raise SystemExit('Unable to read Compose logs; no log contents displayed')
if not result.stdout.strip():
    raise SystemExit('No retained logs found; scan would be inconclusive')
combined = result.stdout + result.stderr
found = [label for label, value in needles.items() if value in combined]
if found:
    print('Log privacy check FAILED; matched labels:', ', '.join(found))
    sys.exit(1)
print('PASS: known synthetic raw banking fields and persisted runtime secrets absent from retained Compose logs')
