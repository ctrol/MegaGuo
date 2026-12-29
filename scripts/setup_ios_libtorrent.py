import argparse
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TARGET = ROOT / 'ios' / 'BtDependencies'
ITORRENT_REPO = 'https://github.com/XITRIX/iTorrent.git'
DEPENDENCIES = ('LibTorrent-Swift', 'GCDWebServer')

SESSION_TEMPLATE = '''import Foundation
import LibTorrent
import GCDWebServers

final class BtTorrentSession: MegaGuoBTSession {
  private let session: Session
  private let server = GCDWebServer()
  private let dataPath: URL
  private var handles: [String: TorrentHandle] = [:]
  private var port: UInt = 0

  init() throws {
    let support = try FileManager.default.url(
      for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true
    )
    dataPath = support.appendingPathComponent("bt", isDirectory: true)
    try FileManager.default.createDirectory(at: dataPath, withIntermediateDirectories: true)
    var settings = Session.Settings()
    session = Session(dataPath, torrentsPath: dataPath, fastResumePath: dataPath, settings: settings)
    server.addHandler(forMethod: "GET", pathRegex: "^/bt/.*$", request: GCDWebServerRequest.self) { request in
      let relative = String(request.path.dropFirst("/bt/".count))
      let file = self.dataPath.appendingPathComponent(relative)
      guard FileManager.default.fileExists(atPath: file.path) else {
        return GCDWebServerResponse(statusCode: 404)
      }
      return GCDWebServerFileResponse(file: file.path, byteRange: request.byteRange)
    }
    server.options[GCDWebServerOption_AutomaticallySuspendInBackground] = false
    try server.start(options: server.options)
    port = server.port
  }

  func resolve(address: String, fileIndex: Int) throws -> [String: Any] {
    let hash = try normalizeHash(address)
    let handle: TorrentHandle
    if let existing = handles[hash] {
      handle = existing
    } else {
      guard let added = try session.add_torrent(params: try AddTorrentParams.fromMagnet(address, savePath: dataPath)) else {
        throw NSError(domain: "BT", code: 1, userInfo: [NSLocalizedDescriptionKey: "无法添加磁力任务"])
      }
      added.set_sequential_download(true)
      handles[hash] = added
      handle = added
    }
    let files = try handle.torrent_file()?.files() ?? []
    var result: [String: Any] = ["hash": hash, "name": handle.name(), "files": files.map { file in
      ["index": file.index, "name": file.path, "length": file.size]
    }]
    if fileIndex >= 0 && fileIndex < files.count {
      let relative = "\(hash)/\(fileIndex)"
      result["url"] = "http://127.0.0.1:\(port)/bt/\(relative)"
      result["fileIndex"] = fileIndex
    }
    return result
  }

  func status(hash: String) -> [String: Any]? {
    guard let handle = handles[hash] else { return nil }
    let status = handle.status()
    return ["hash": hash, "progress": status.progress, "peers": status.num_peers]
  }

  func cancel(hash: String) -> Bool {
    guard let handle = handles.removeValue(forKey: hash) else { return false }
    session.remove_torrent(handle.info_hash(), delete_files: false)
    return true
  }

  func close() {
    server.stop()
    handles.removeAll()
  }

  private func normalizeHash(_ address: String) throws -> String {
    let lower = address.lowercased()
    if lower.hasPrefix("magnet:?xt=urn:btih:") {
      let rest = String(address.dropFirst("magnet:?xt=urn:btih:".count))
      return rest.components(separatedBy: "&").first?.lowercased() ?? ""
    }
    return lower
  }
}
'''


def fetch_dependencies(source: Path):
    for name in DEPENDENCIES:
        origin = source / 'Submodules' / name
        if not origin.is_dir():
            raise SystemExit(f'缺少依赖目录：{origin}')
        target = TARGET / name
        if target.exists():
            shutil.rmtree(target)
        shutil.copytree(origin, target)
        print(f'已导入 {name}')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--itorent', help='本地 XITRIX/iTorrent 检出目录')
    parser.add_argument('--clone', action='store_true', help='自动浅克隆 iTorrent 读取依赖封装')
    options = parser.parse_args()
    if not options.itorent and not options.clone:
        parser.error('需要 --itorent <路径> 或 --clone')

    source = Path(options.itorent).expanduser().resolve() if options.itorent else ROOT / '.itorent-src'
    if options.clone and not source.is_dir():
        subprocess.run(
            ['git', 'clone', '--depth', '1', IITORRENT_REPO, str(source)],
            check=True,
        )
    TARGET.mkdir(parents=True, exist_ok=True)
    fetch_dependencies(source)
    generated = ROOT / 'ios' / 'Runner' / 'BtTorrentSession.swift'
    generated.write_text(SESSION_TEMPLATE, encoding='utf-8')
    print('已生成 ios/Runner/BtTorrentSession.swift 模板')
    print('下一步：将 libtorrent 2.0.11 + Boost + OpenSSL 的 iOS XCFramework 加入 ios/Runner.xcodeproj，')
    print('在 AppDelegate 中调用 BtTorrentBridge.shared.register(session: try BtTorrentSession())，')
    print('并按 XCFramework 的实际 Swift 接口校对 BtTorrentSession.swift 后执行实机验证。')


if __name__ == '__main__':
    main()
