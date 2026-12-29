import argparse
import base64
import hashlib
import json
import os
import re
import sys
import urllib.error
import urllib.request
import zipfile
from pathlib import Path

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat

ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / 'modules' / 'source'
PACKAGES = ROOT / 'modules' / 'packages'
INDEX = ROOT / 'modules' / 'index.json'
EMBEDDED_INDEX = ROOT / 'native' / 'core' / 'module_data' / 'index.json'
REPOSITORY = 'ctrol/MegaGuo'
BRANCH = 'main'
MODULE_FILES = ('manifest.json', 'main.js')
ID_PATTERN = re.compile(r'^[a-z0-9][a-z0-9_-]{0,31}$')
VERSION_PATTERN = re.compile(r'^\d+\.\d+\.\d+$')


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def collect():
    items = []
    for directory in sorted(SOURCE.iterdir()):
        if not directory.is_dir():
            continue
        module_id = directory.name
        if not ID_PATTERN.match(module_id):
            raise SystemExit(f'模块标识无效：{directory}')
        files = {}
        for name in MODULE_FILES:
            path = directory / name
            if not path.is_file():
                raise SystemExit(f'模块 {module_id} 缺少 {name}')
            files[name] = path.read_bytes()
        manifest = json.loads(files['manifest.json'].decode('utf-8'))
        if manifest.get('id') != module_id:
            raise SystemExit(f'模块 {module_id} 的清单 ID 不一致')
        version = str(manifest.get('version', ''))
        if not VERSION_PATTERN.match(version):
            raise SystemExit(f'模块 {module_id} 版本号无效：{version}')
        api = int(manifest.get('api', 1))
        if api < 1:
            raise SystemExit(f'模块 {module_id} 接口版本无效')
        PACKAGES.mkdir(parents=True, exist_ok=True)
        archive = PACKAGES / f'{module_id}-{version}.zip'
        with zipfile.ZipFile(archive, 'w', zipfile.ZIP_DEFLATED) as writer:
            for name in MODULE_FILES:
                writer.writestr(name, files[name])
        entry = {
            'id': module_id,
            'name': manifest.get('name', module_id),
            'version': version,
            'description': manifest.get('description', ''),
            'api': api,
            'adult': bool(manifest.get('adult', False)),
            'repo': REPOSITORY,
            'tag': BRANCH,
            'path': f'modules/source/{module_id}',
            'sha256': {name: sha256(files[name]) for name in MODULE_FILES},
        }
        items.append((entry, archive.read_bytes()))
    return items


def write_index(items):
    payload = json.dumps({'format': 1, 'modules': [entry for entry, _ in items]}, ensure_ascii=False, indent=2) + '\n'
    INDEX.write_text(payload, encoding='utf-8')
    EMBEDDED_INDEX.parent.mkdir(parents=True, exist_ok=True)
    EMBEDDED_INDEX.write_text(payload, encoding='utf-8')
    return payload


def signing_key():
    raw = os.environ.get('MODULE_SIGNING_KEY', '').strip()
    if not raw:
        raise SystemExit('缺少 MODULE_SIGNING_KEY（Base64 32 字节 Ed25519 私钥种子）')
    seed = base64.b64decode(raw)
    if len(seed) != 32:
        raise SystemExit('MODULE_SIGNING_KEY 必须为 32 字节')
    return Ed25519PrivateKey.from_private_bytes(seed)


def publish(items):
    server = os.environ.get('MODULE_UPDATE_URL', '').strip().split(',')[0].strip()
    token = os.environ.get('MODULE_PUBLISH_TOKEN', '').strip()
    if not server or not token:
        raise SystemExit('发布需要 MODULE_UPDATE_URL 与 MODULE_PUBLISH_TOKEN')
    key = signing_key()

    def upload(path, body, content_type, extra=None):
        request = urllib.request.Request(
            f'{server.rstrip("/")}{path}',
            data=body,
            method='PUT',
            headers={'Authorization': f'Bearer {token}', 'Content-Type': content_type, **(extra or {})},
        )
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                if response.status != 200:
                    raise SystemExit(f'上传 {path} 失败：HTTP {response.status}')
        except urllib.error.HTTPError as err:
            raise SystemExit(f'上传 {path} 失败：HTTP {err.code} {err.read().decode("utf-8", "replace")}')

    for entry, archive in items:
        filename = f'{entry["id"]}-{entry["version"]}.zip'
        upload(f'/v1/modules/{entry["id"]}/{filename}', archive, 'application/zip', {'X-Package-SHA256': sha256(archive)})
        signature = base64.b64encode(key.sign(archive)).decode('ascii')
        manifest = {
            'format': 1,
            'apis': {
                str(entry['api']): {
                    'version': entry['version'],
                    'sha256': sha256(archive),
                    'sig': signature,
                    'path': filename,
                }
            },
        }
        upload(f'/v1/modules/{entry["id"]}/latest.json', json.dumps(manifest).encode('utf-8'), 'application/json')
        print(f'已发布 {entry["id"]} {entry["version"]} (api {entry["api"]})')


def keygen():
    key = Ed25519PrivateKey.generate()
    private = base64.b64encode(key.private_bytes_raw()).decode('ascii')
    public = base64.b64encode(key.public_key().public_bytes(Encoding.Raw, PublicFormat.Raw)).decode('ascii')
    print('MODULE_SIGNING_KEY=' + private)
    print('MODULE_UPDATE_PUBLIC_KEY=' + public)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--publish', action='store_true')
    parser.add_argument('--keygen', action='store_true')
    options = parser.parse_args()
    if options.keygen:
        keygen()
        return
    items = collect()
    write_index(items)
    print(f'已生成索引：{len(items)} 个模块')
    if options.publish:
        publish(items)


if __name__ == '__main__':
    main()
