import Flutter
import Foundation

protocol MegaGuoBTSession: AnyObject {
  func resolve(address: String, fileIndex: Int) throws -> [String: Any]
  func status(hash: String) -> [String: Any]?
  func cancel(hash: String) -> Bool
  func close()
}

final class BtTorrentBridge {
  static let shared = BtTorrentBridge()
  private var session: MegaGuoBTSession?

  func register(session: MegaGuoBTSession) {
    self.session = session
  }

  func install(messenger: FlutterBinaryMessenger) {
    let channel = FlutterMethodChannel(
      name: "megaguo/bt",
      binaryMessenger: messenger
    )
    channel.setMethodCallHandler { [weak self] call, result in
      guard let self else {
        result(FlutterError(code: "BT_UNAVAILABLE", message: "BT session unavailable", details: nil))
        return
      }
      let args = call.arguments as? [String: Any] ?? [:]
      switch call.method {
      case "resolve":
        guard let address = args["address"] as? String else {
          result(FlutterError(code: "BT_INVALID_ARGUMENT", message: "missing address", details: nil))
          return
        }
        do {
          guard let session else {
            result(FlutterError(code: "BT_UNAVAILABLE", message: "libtorrent is not installed", details: nil))
            return
          }
          result(["ok": true, "data": try session.resolve(address: address, fileIndex: args["fileIndex"] as? Int ?? -1)])
        } catch {
          result(FlutterError(code: "BT_RESOLVE_FAILED", message: String(describing: error), details: nil))
        }
      case "status":
        guard let hash = args["hash"] as? String else {
          result(FlutterError(code: "BT_INVALID_ARGUMENT", message: "missing hash", details: nil))
          return
        }
        result(session?.status(hash: hash) ?? [:])
      case "cancel":
        guard let hash = args["hash"] as? String else {
          result(FlutterError(code: "BT_INVALID_ARGUMENT", message: "missing hash", details: nil))
          return
        }
        result(session?.cancel(hash: hash) ?? false)
      default:
        result(FlutterMethodNotImplemented)
      }
    }
  }
}
