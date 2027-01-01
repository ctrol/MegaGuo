import Foundation
import Flutter
import UIKit

/// 应用内获取升级包与唤起侧载工具安装（AltStore / SideStore / 系统分享面板）。
/// iOS 沙盒不允许应用静默覆盖安装另一个应用，最后一步仍需系统或侧载工具确认。
final class IpaUpdater: NSObject, URLSessionDownloadDelegate {
  private let channel: FlutterMethodChannel
  private var session: URLSession?
  private var task: URLSessionDownloadTask?
  private var pendingResult: FlutterResult?
  private var targetFile: URL?
  private var savedFile: URL?
  private var lastProgressAt: Date = .distantPast

  init(messenger: FlutterBinaryMessenger) {
    channel = FlutterMethodChannel(name: "duanju/ipa_update", binaryMessenger: messenger)
    super.init()
    channel.setMethodCallHandler { [weak self] call, result in
      guard let self else {
        result(FlutterError(code: "UNAVAILABLE", message: "updater unavailable", details: nil))
        return
      }
      self.handle(call, result: result)
    }
  }

  private var updatesDirectory: URL? {
    FileManager.default.urls(for: .documentDirectory, in: .userDomainMask).first?
      .appendingPathComponent("Updates", isDirectory: true)
  }

  private func handle(_ call: FlutterMethodCall, result: @escaping FlutterResult) {
    let args = call.arguments as? [String: Any] ?? [:]
    switch call.method {
    case "canOpenAltStore":
      result(canOpen("altstore://"))
    case "canOpenSideStore":
      result(canOpen("sidestore://"))
    case "openSource":
      guard let urlString = args["url"] as? String,
            let url = URL(string: urlString), url.scheme == "https" else {
        result(false)
        return
      }
      let scheme = args["app"] as? String == "sidestore" ? "sidestore://source?url=" : "altstore://source?url="
      let allowed = CharacterSet.urlQueryAllowed.subtracting(CharacterSet(charactersIn: "?&=#"))
      guard let encoded = url.absoluteString.addingPercentEncoding(withAllowedCharacters: allowed),
            let target = URL(string: scheme + encoded) else {
        result(false)
        return
      }
      open(target, result: result)
    case "cachedPath":
      guard let name = sanitizedName(args["fileName"] as? String),
            let directory = updatesDirectory,
            let info = fileInfo(directory.appendingPathComponent(name)) else {
        result(nil)
        return
      }
      result(info)
    case "download":
      guard let urlString = args["url"] as? String,
            let url = URL(string: urlString),
            url.scheme == "https" || url.scheme == "http",
            let name = sanitizedName(args["fileName"] as? String),
            let directory = updatesDirectory else {
        result(FlutterError(code: "INVALID_ARGUMENT", message: "invalid url or file name", details: nil))
        return
      }
      startDownload(url: url, fileName: name, directory: directory, result: result)
    case "cancel":
      cancel()
      result(true)
    case "share":
      guard let path = args["path"] as? String, !path.isEmpty else {
        result(false)
        return
      }
      share(URL(fileURLWithPath: path), result: result)
    default:
      result(FlutterMethodNotImplemented)
    }
  }

  private func fileInfo(_ file: URL) -> [String: Any]? {
    guard FileManager.default.fileExists(atPath: file.path),
          let attributes = try? FileManager.default.attributesOfItem(atPath: file.path),
          let size = attributes[.size] as? NSNumber else { return nil }
    return ["path": file.path, "size": size.int64Value]
  }

  private func sanitizedName(_ raw: String?) -> String? {
    guard let raw, !raw.isEmpty, raw.count <= 160 else { return nil }
    let pattern = try? NSRegularExpression(pattern: #"^[A-Za-z0-9._+-]+\.ipa$"#)
    let range = NSRange(location: 0, length: raw.utf16.count)
    return pattern?.firstMatch(in: raw, options: [], range: range) != nil ? raw : nil
  }

  private func canOpen(_ scheme: String) -> Bool {
    guard let url = URL(string: scheme) else { return false }
    return UIApplication.shared.canOpenURL(url)
  }

  private func open(_ url: URL, result: @escaping FlutterResult) {
    DispatchQueue.main.async {
      guard UIApplication.shared.canOpenURL(url) else {
        result(false)
        return
      }
      UIApplication.shared.open(url, options: [:]) { opened in
        result(opened)
      }
    }
  }

  private func startDownload(
    url: URL,
    fileName: String,
    directory: URL,
    result: @escaping FlutterResult
  ) {
    cancel()
    do {
      try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    } catch {
      result(FlutterError(code: "DIRECTORY", message: error.localizedDescription, details: nil))
      return
    }
    pendingResult = result
    targetFile = directory.appendingPathComponent(fileName)
    savedFile = nil
    lastProgressAt = .distantPast
    let configuration = URLSessionConfiguration.default
    configuration.timeoutIntervalForRequest = 60
    configuration.waitsForConnectivity = true
    let session = URLSession(configuration: configuration, delegate: self, delegateQueue: .main)
    self.session = session
    let task = session.downloadTask(with: url)
    self.task = task
    task.resume()
  }

  private func cancel() {
    task?.cancel()
    task = nil
    session?.invalidateAndCancel()
    session = nil
    targetFile = nil
    savedFile = nil
    cancelPending()
  }

  private func cancelPending() {
    pendingResult?(false)
    pendingResult = nil
  }

  private func finish(payload: Any?, error: Error?) {
    let result = pendingResult
    pendingResult = nil
    task = nil
    targetFile = nil
    savedFile = nil
    session?.finishTasksAndInvalidate()
    session = nil
    if let error {
      result?(FlutterError(code: "DOWNLOAD_FAILED", message: error.localizedDescription, details: nil))
    } else {
      result?(payload)
    }
  }

  func urlSession(
    _ session: URLSession,
    downloadTask: URLSessionDownloadTask,
    didWriteData bytesWritten: Int64,
    totalBytesWritten: Int64,
    totalBytesExpectedToWrite: Int64
  ) {
    let now = Date()
    guard now.timeIntervalSince(lastProgressAt) >= 0.1 else { return }
    lastProgressAt = now
    let percent = totalBytesExpectedToWrite > 0
      ? Double(totalBytesWritten) / Double(totalBytesExpectedToWrite)
      : -1
    channel.invokeMethod("progress", arguments: [
      "received": totalBytesWritten,
      "expected": totalBytesExpectedToWrite,
      "percent": percent,
    ])
  }

  func urlSession(
    _ session: URLSession,
    downloadTask: URLSessionDownloadTask,
    didFinishDownloadingTo location: URL
  ) {
    guard downloadTask.error == nil, let target = targetFile else {
      try? FileManager.default.removeItem(at: location)
      return
    }
    let manager = FileManager.default
    do {
      if manager.fileExists(atPath: target.path) {
        try manager.removeItem(at: target)
      }
      try manager.moveItem(at: location, to: target)
      savedFile = target
    } catch {
      try? manager.removeItem(at: location)
      savedFile = nil
      // 保存失败信息留到 didCompleteWithError 回传
      saveError = error
    }
  }

  private var saveError: Error?

  func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
    if let error {
      finish(payload: nil, error: error)
      return
    }
    if let saveError {
      self.saveError = nil
      finish(payload: nil, error: saveError)
      return
    }
    guard let savedFile, let info = fileInfo(savedFile) else {
      finish(payload: nil, error: NSError(domain: "IpaUpdater", code: 1, userInfo: [
        NSLocalizedDescriptionKey: "下载完成但无法保存安装包",
      ]))
      return
    }
    finish(payload: info, error: nil)
  }

  private func share(_ url: URL, result: @escaping FlutterResult) {
    guard FileManager.default.fileExists(atPath: url.path) else {
      result(false)
      return
    }
    DispatchQueue.main.async {
      guard let root = UIApplication.shared.connectedScenes
        .compactMap({ $0 as? UIWindowScene })
        .flatMap({ $0.windows })
        .first(where: { $0.isKeyWindow })?.rootViewController else {
        result(false)
        return
      }
      var presenter = root
      while let presented = presenter.presentedViewController {
        presenter = presented
      }
      let activity = UIActivityViewController(activityItems: [url], applicationActivities: nil)
      activity.completionWithItemsHandler = { _, completed, _, error in
        result(completed && error == nil)
      }
      if let popover = activity.popoverPresentationController {
        popover.sourceView = presenter.view
        popover.sourceRect = CGRect(
          x: presenter.view.bounds.midX,
          y: presenter.view.bounds.midY,
          width: 1,
          height: 1
        )
        popover.permittedArrowDirections = []
      }
      presenter.present(activity, animated: true)
    }
  }
}
