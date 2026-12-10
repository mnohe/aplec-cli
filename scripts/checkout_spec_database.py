"""Check out the single authoritative specification database for a qualification run.

CI supplies its read URL and optional scoped HTTPS credential through the environment.
Commit object IDs select this immediate build observation, not durable product references.
"""
import argparse
import base64
import os
from pathlib import Path
import re
import subprocess
from urllib.parse import urlsplit


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--destination', type=Path, required=True)
    parser.add_argument('--revision')
    args = parser.parse_args()
    url = os.environ.get('APLEC_SPEC_DATABASE_URL', '')
    if not url or url.startswith('-'):
        raise SystemExit('Configure APLEC_SPEC_DATABASE_URL for the authoritative aplec-db repository.')
    selected = urlsplit(url)
    if selected.username or selected.password:
        raise SystemExit('Use a scoped read credential rather than embedding credentials in the repository URL.')
    if args.destination.exists():
        raise SystemExit('Refuse to replace an existing qualification checkout.')
    if args.revision and not re.fullmatch(r'[0-9a-f]{40}|[0-9a-f]{64}', args.revision):
        raise SystemExit('Expected an exact Git observation for this qualification run.')
    env = dict(os.environ, GIT_TERMINAL_PROMPT='0', GCM_INTERACTIVE='never')
    token = env.pop('APLEC_SPEC_DATABASE_READ_TOKEN', '')
    if token:
        if selected.scheme != 'https' or selected.username or selected.password or not selected.hostname:
            raise SystemExit('A supplied read token requires an HTTPS URL without embedded credentials.')
        username = env.pop('APLEC_SPEC_DATABASE_USERNAME', 'git') or 'git'
        credential = base64.b64encode(f'{username}:{token}'.encode()).decode()
        # Scope the header to this repository URL and keep it out of argv and disk config.
        offset = int(env.get('GIT_CONFIG_COUNT', '0'))
        for key, value in [('credential.helper', ''), (f'http.{url}.extraheader', f'Authorization: Basic {credential}')]:
            env[f'GIT_CONFIG_KEY_{offset}'], env[f'GIT_CONFIG_VALUE_{offset}'] = key, value
            offset += 1
        env['GIT_CONFIG_COUNT'] = str(offset)
    subprocess.run(['git', 'clone', '--branch', 'aplec', '--', url, str(args.destination)], env=env, check=True)
    if args.revision:
        subprocess.run(['git', '-C', str(args.destination), 'checkout', '--detach', args.revision], env=env, check=True)
    if not (args.destination / 'specs/specifications.adoc').is_file():
        raise SystemExit('The selected database has no authoritative Aplec specification tree.')


if __name__ == '__main__':
    main()
