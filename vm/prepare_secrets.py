#!/usr/bin/env python3
"""Provision persistent secrets without printing them or replacing an existing key."""
import base64
import os
from pathlib import Path
import secrets
import tempfile

root = Path(__file__).resolve().parent.parent / '.devcontainer'
master = root / 'mm.runtime.env'

def write(path, values):
    fd, name = tempfile.mkstemp(prefix='.runtime-', dir=root)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, 'w') as f:
            for key, value in values.items():
                if '\n' in value or '\r' in value:
                    raise SystemExit('Invalid newline in runtime secret')
                f.write(f'{key}={value}\n')
            f.flush()
            os.fsync(f.fileno())
        os.replace(name, path)
    finally:
        if os.path.exists(name):
            os.unlink(name)

if master.exists():
    values = dict(line.split('=', 1) for line in master.read_text().splitlines() if line)
    supplied = os.environ.get('MM_BANK_ENCRYPTION_KEY')
    if supplied and supplied != values.get('MM_BANK_ENCRYPTION_KEY'):
        raise SystemExit('Supplied bank key differs from persisted key; rotation must be explicit')
else:
    if os.environ.get('MM_EXISTING_VOLUME') == '1':
        raise SystemExit('Existing database volume has no runtime secrets file. Restore its secrets; refusing replacement credentials.')
    values = {
        'MM_BANK_ENCRYPTION_KEY': os.environ.get('MM_BANK_ENCRYPTION_KEY') or base64.b64encode(secrets.token_bytes(32)).decode(),
        'POSTGRES_PASSWORD': secrets.token_hex(32),
        'MM_MONEY_PASSWORD': secrets.token_hex(32),
        'MM_BANK_PASSWORD': secrets.token_hex(32),
    }
try:
    if len(base64.b64decode(values['MM_BANK_ENCRYPTION_KEY'], validate=True)) != 32:
        raise ValueError()
    for key in ('POSTGRES_PASSWORD', 'MM_MONEY_PASSWORD', 'MM_BANK_PASSWORD'):
        if len(values[key]) < 24 or not all(c in '0123456789abcdef' for c in values[key]):
            raise ValueError()
except (KeyError, ValueError):
    raise SystemExit('Invalid persisted secret format; refusing to replace it')
write(master, values)
def dsn(user, password):
    return f'postgres://{user}:{password}@warchest-postgres-mm:5432/money_module?sslmode=disable'
write(root / 'postgres.runtime.env', {'POSTGRES_PASSWORD': values['POSTGRES_PASSWORD']})
write(root / 'money.runtime.env', {
    'MM_DATABASE_URL': dsn('mm_money', values['MM_MONEY_PASSWORD']),
    'MM_BANK_ENCRYPTION_KEY': values['MM_BANK_ENCRYPTION_KEY'],
})
write(root / 'banking.runtime.env', {
    'MM_BANK_DATABASE_URL': dsn('mm_bank', values['MM_BANK_PASSWORD']),
    'MM_BANK_ENCRYPTION_KEY': values['MM_BANK_ENCRYPTION_KEY'],
})
write(root / 'migrate.runtime.env', {
    'MM_ADMIN_DATABASE_URL': dsn('postgres', values['POSTGRES_PASSWORD']),
    'MM_MONEY_PASSWORD': values['MM_MONEY_PASSWORD'],
    'MM_BANK_PASSWORD': values['MM_BANK_PASSWORD'],
})
