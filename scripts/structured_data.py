"""Read authored YAML inputs while retaining legacy JSON compatibility."""

import json
import math
from pathlib import Path
import re
import sys


def yaml_module():
    local = Path(__file__).resolve().parents[1] / '.local/python-deps'
    if local.is_dir() and str(local) not in sys.path:
        sys.path.insert(0, str(local))
    try:
        import yaml
    except ModuleNotFoundError as error:
        if error.name != 'yaml':
            raise
        raise RuntimeError('Install Python dependencies with: python -m pip install -r cli/scripts/requirements.txt') from None
    return yaml


def unique_mapping(pairs):
    result = {}
    for key, value in pairs:
        if not isinstance(key, str):
            raise ValueError('Configuration mapping keys must be strings')
        if key in result:
            raise ValueError(f'Duplicate configuration key: {key}')
        result[key] = value
    return result


def json_value(value):
    if isinstance(value, dict):
        for item in value.values():
            json_value(item)
    elif isinstance(value, list):
        for item in value:
            json_value(item)
    elif isinstance(value, float) and not math.isfinite(value):
        raise ValueError('Configuration numbers must be finite')
    elif value is not None and not isinstance(value, (str, bool, int, float)):
        raise ValueError(f'Unsupported configuration value: {type(value).__name__}')


def read_document(path, max_bytes=8 << 20):
    path = Path(path)
    with path.open('rb') as stream:
        raw = stream.read(max_bytes + 1)
    if len(raw) > max_bytes:
        raise ValueError(f'Structured document exceeds {max_bytes} bytes: {path}')
    text = raw.decode('utf-8')
    def reject_constant(token):
        # Python otherwise accepts these nonstandard constants as numbers.
        raise json.JSONDecodeError(f'Nonstandard JSON constant: {token}', text, 0)

    try:
        # JSON string syntax is not interchangeable with YAML string syntax.
        # Preserve standard JSON semantics regardless of the authored filename.
        value = json.loads(text, object_pairs_hook=unique_mapping, parse_constant=reject_constant)
    except json.JSONDecodeError:
        if path.suffix.lower() == '.json':
            raise
        yaml = yaml_module()
        if any(isinstance(token, (yaml.tokens.AliasToken, yaml.tokens.AnchorToken, yaml.tokens.TagToken))
               for token in yaml.scan(text)):
            raise ValueError('Configuration aliases, anchors and explicit tags are not supported')

        class Loader(yaml.SafeLoader):
            pass

        # Match the JSON-compatible YAML core schema used by the Go readers.
        # PyYAML's default YAML 1.1 resolver treats ordinary names such as ON
        # and values such as yes/no as booleans.
        Loader.yaml_implicit_resolvers = {
            key: [(tag, pattern) for tag, pattern in resolvers
                  if tag not in ('tag:yaml.org,2002:bool', 'tag:yaml.org,2002:int', 'tag:yaml.org,2002:float')]
            for key, resolvers in Loader.yaml_implicit_resolvers.items()}
        Loader.add_implicit_resolver('tag:yaml.org,2002:bool',
                                    re.compile(r'^(?:true|True|TRUE|false|False|FALSE)$'),
                                    list('tTfF'))
        Loader.add_implicit_resolver('tag:yaml.org,2002:int', re.compile(
            r'^[-+]?(?:0[bB][01_]+|0[oO][0-7_]+|0[xX][0-9a-fA-F_]+|[0-9][0-9_]*)$'),
            list('-+0123456789'))
        Loader.add_implicit_resolver('tag:yaml.org,2002:float', re.compile(
            r'^(?:[-+]?(?:\.[0-9_]+|[0-9_]+(?:\.[0-9_]*)?)(?:[eE][-+]?[0-9_]+)?'
            r'|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$'), list('-+0123456789.'))

        def integer(loader, node):
            # yaml.v3 accepts both explicit bases and legacy octal. Invalid
            # octal digits and overflowing ordinary decimals resolve as float,
            # then Aplec restores their exact decimal integer before projection.
            text = loader.construct_scalar(node).replace('_', '')
            unsigned = text.lstrip('+-')
            explicit = unsigned.lower().startswith(('0x', '0o', '0b'))
            legacy_octal = len(unsigned) > 1 and unsigned.startswith('0') and all(c in '01234567' for c in unsigned)
            base = 0 if explicit else 8 if legacy_octal else 10
            value = int(text, base)
            if explicit or legacy_octal:
                lower = -(1 << 63) if text.startswith('-') else 0
                upper = (1 << 63) - 1 if text.startswith('-') else (1 << 64) - 1
                if lower <= value <= upper:
                    return value
                if explicit:
                    return node.value
                value = int(text, 10)
            return value if math.isfinite(float(text)) else node.value

        def floating(loader, node):
            text = loader.construct_scalar(node).replace('_', '')
            lowered = text.lower()
            value = float(lowered.replace('.inf', 'inf').replace('.nan', 'nan'))
            if not math.isfinite(value):
                raise ValueError('Configuration numbers must be finite')
            # Match encoding/json's fixed notation for integral float values.
            return int(value) if value.is_integer() and abs(value) < 1e21 else value

        Loader.add_constructor('tag:yaml.org,2002:int', integer)
        Loader.add_constructor('tag:yaml.org,2002:float', floating)

        def mapping(loader, node):
            return unique_mapping((loader.construct_object(key), loader.construct_object(value))
                                  for key, value in node.value)

        Loader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, mapping)
        value = yaml.load(text, Loader=Loader)
    json_value(value)
    return value


def yaml_text(value):
    yaml = yaml_module()
    return yaml.safe_dump(value, allow_unicode=True, sort_keys=False, width=120)
