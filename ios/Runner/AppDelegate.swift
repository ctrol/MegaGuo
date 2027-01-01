import Flutter
import UIKit
import DuanjuCore
import CFNetwork
import AVFoundation
import AVKit
import MediaPlayer

@main
@objc class AppDelegate: FlutterAppDelegate, FlutterImplicitEngineDelegate {
  private var originalBrightness: CGFloat?
  private let volumeView = MPVolumeView(frame: CGRect(x: -100, y: -100, width: 1, height: 1))
  private var mediaControls: MediaControls?
  private var airPlay: AirPlayController?
  private var ipaUpdater: IpaUpdater?
  private var deviceChannel: FlutterMethodChannel?
  private var memoryWarningObserver: NSObjectProtocol?

  private var keyWindow: UIWindow? {
    UIApplication.shared.connectedScenes
      .compactMap { $0 as? UIWindowScene }
      .flatMap { $0.windows }
      .first { $0.isKeyWindow }
  }

  private var screen: UIScreen? { keyWindow?.screen }

  override func application(
    _ application: UIApplication,
    didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]?
  ) -> Bool {
    ZgjEnsureCoreLinked()
    return super.application(application, didFinishLaunchingWithOptions: launchOptions)
  }

  func didInitializeImplicitFlutterEngine(_ engineBridge: FlutterImplicitEngineBridge) {
    GeneratedPluginRegistrant.register(with: engineBridge.pluginRegistry)
    if let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "NetworkChanges") {
      registrar.publish(NetworkChanges(messenger: registrar.messenger()))
    }
    if let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "MediaControls") {
      mediaControls = MediaControls(messenger: registrar.messenger())
    }
    if let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "AirPlay") {
      airPlay = AirPlayController(messenger: registrar.messenger())
    }
    if let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "IpaUpdater") {
      ipaUpdater = IpaUpdater(messenger: registrar.messenger())
    }
    if let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "DeviceSettings") {
      let channel = FlutterMethodChannel(name: "duanju/device", binaryMessenger: registrar.messenger())
      deviceChannel = channel
      channel.setMethodCallHandler { call, result in
        if AppleDiagnostics.handle(call, result: result, channel: channel) { return }
        if call.method == "battery" {
          let device = UIDevice.current
          device.isBatteryMonitoringEnabled = true
          guard device.batteryLevel >= 0 else {
            result(nil)
            return
          }
          result(["level": Int((device.batteryLevel * 100).rounded()),
                  "charging": device.batteryState == .charging || device.batteryState == .full])
          return
        }
        let arguments = call.arguments as? [String: Any]
        switch call.method {
        case "getBrightness":
          result(self.screen.map { Double($0.brightness) })
          return
        case "setBrightness":
          guard let screen = self.screen, let value = arguments?["brightness"] as? Double else {
            result(nil)
            return
          }
          if self.originalBrightness == nil { self.originalBrightness = screen.brightness }
          screen.brightness = CGFloat(min(max(value, 0.01), 1))
          result(true)
          return
        case "resetBrightness":
          if let original = self.originalBrightness { self.screen?.brightness = original }
          self.originalBrightness = nil
          result(true)
          return
        case "volume":
          result(Double(AVAudioSession.sharedInstance().outputVolume))
          return
        case "setVolume":
          if let value = arguments?["volume"] as? Double {
            if self.volumeView.superview == nil { self.keyWindow?.addSubview(self.volumeView) }
            let slider = self.volumeView.subviews.first { $0 is UISlider } as? UISlider
            slider?.value = Float(min(max(value, 0), 1))
          }
          result(nil)
          return
        default:
          break
        }
        guard call.method == "systemProxy" else {
          result(FlutterMethodNotImplemented)
          return
        }
        let settings = CFNetworkCopySystemProxySettings()?.takeRetainedValue() as? [String: Any] ?? [:]
        func address(_ prefix: String) -> String {
          guard (settings["\(prefix)Enable"] as? NSNumber)?.boolValue == true,
                let host = settings["\(prefix)Proxy"] as? String,
                let port = settings["\(prefix)Port"] as? NSNumber,
                !host.isEmpty, port.intValue > 0 else { return "" }
          let name = host.contains(":") ? "[\(host)]" : host
          return "http://\(name):\(port.intValue)"
        }
        let http = address("HTTP")
        let https = address("HTTPS")
        result(["http": http, "https": https.isEmpty ? http : https,
                "bypass": settings["ExceptionsList"] as? [String] ?? [],
                "pac": (settings["ProxyAutoConfigEnable"] as? NSNumber)?.boolValue == true])
      }
    }
    if memoryWarningObserver == nil {
      memoryWarningObserver = NotificationCenter.default.addObserver(
        forName: UIApplication.didReceiveMemoryWarningNotification,
        object: nil,
        queue: .main
      ) { [weak self] _ in
        self?.deviceChannel?.invokeMethod("memoryWarning", arguments: nil)
      }
    }
  }
}

final class MediaControls {
  private let channel: FlutterMethodChannel
  private var targets: [(MPRemoteCommand, Any)] = []
  private var observers: [NSObjectProtocol] = []
  private var artworkPath = ""
  private var artwork: MPMediaItemArtwork?
  private var playing = false
  private var resumeAfterInterruption = false

  init(messenger: FlutterBinaryMessenger) {
    channel = FlutterMethodChannel(name: "duanju/media", binaryMessenger: messenger)
    channel.setMethodCallHandler { [weak self] call, result in
      switch call.method {
      case "update":
        self?.update(call.arguments as? [String: Any] ?? [:])
      case "clear":
        self?.clear()
      default:
        result(FlutterMethodNotImplemented)
        return
      }
      result(nil)
    }
    let center = NotificationCenter.default
    observers.append(center.addObserver(
      forName: AVAudioSession.interruptionNotification, object: nil, queue: .main
    ) { [weak self] note in
      guard let self, !self.targets.isEmpty,
            let raw = note.userInfo?[AVAudioSessionInterruptionTypeKey] as? UInt,
            let type = AVAudioSession.InterruptionType(rawValue: raw) else { return }
      if type == .began {
        self.resumeAfterInterruption = self.playing
        if self.playing { self.send("pause") }
        return
      }
      let options = AVAudioSession.InterruptionOptions(
        rawValue: note.userInfo?[AVAudioSessionInterruptionOptionKey] as? UInt ?? 0)
      if self.resumeAfterInterruption && options.contains(.shouldResume) { self.send("play") }
      self.resumeAfterInterruption = false
    })
    observers.append(center.addObserver(
      forName: AVAudioSession.routeChangeNotification, object: nil, queue: .main
    ) { [weak self] note in
      guard let self, self.playing,
            let raw = note.userInfo?[AVAudioSessionRouteChangeReasonKey] as? UInt,
            AVAudioSession.RouteChangeReason(rawValue: raw) == .oldDeviceUnavailable else { return }
      self.send("pause")
    })
  }

  private func send(_ command: String, positionMs: Double? = nil) {
    var arguments: [String: Any] = ["command": command]
    if let positionMs { arguments["positionMs"] = positionMs }
    // 音频会话/耳机路由通知可能从非主线程触发，Flutter 通道调用统一回到主线程。
    if Thread.isMainThread {
      channel.invokeMethod("command", arguments: arguments)
    } else {
      DispatchQueue.main.async { [weak self] in
        self?.channel.invokeMethod("command", arguments: arguments)
      }
    }
  }

  private func bind(_ command: MPRemoteCommand, _ handler: @escaping (MPRemoteCommandEvent) -> Void) {
    let token = command.addTarget { event in
      handler(event)
      return .success
    }
    targets.append((command, token))
  }

  private func update(_ args: [String: Any]) {
    let commands = MPRemoteCommandCenter.shared()
    if targets.isEmpty {
      let session = AVAudioSession.sharedInstance()
      try? session.setCategory(.playback, mode: .moviePlayback)
      try? session.setActive(true)
      bind(commands.playCommand) { [weak self] _ in self?.send("play") }
      bind(commands.pauseCommand) { [weak self] _ in self?.send("pause") }
      bind(commands.togglePlayPauseCommand) { [weak self] _ in self?.send("toggle") }
      bind(commands.nextTrackCommand) { [weak self] _ in self?.send("next") }
      bind(commands.previousTrackCommand) { [weak self] _ in self?.send("previous") }
      bind(commands.changePlaybackPositionCommand) { [weak self] event in
        guard let event = event as? MPChangePlaybackPositionCommandEvent else { return }
        self?.send("seek", positionMs: event.positionTime * 1000)
      }
    }
    playing = args["playing"] as? Bool ?? false
    commands.previousTrackCommand.isEnabled = args["hasPrevious"] as? Bool ?? false
    commands.nextTrackCommand.isEnabled = args["hasNext"] as? Bool ?? false
    let path = args["artwork"] as? String ?? ""
    if path != artworkPath {
      artworkPath = path
      artwork = path.isEmpty ? nil : UIImage(contentsOfFile: path).map { image in
        MPMediaItemArtwork(boundsSize: image.size) { _ in image }
      }
    }
    let rate = (args["rate"] as? NSNumber)?.doubleValue ?? 1
    let duration = ((args["durationMs"] as? NSNumber)?.doubleValue ?? 0) / 1000
    var info: [String: Any] = [
      MPMediaItemPropertyTitle: args["title"] as? String ?? "",
      MPMediaItemPropertyArtist: args["subtitle"] as? String ?? "",
      MPNowPlayingInfoPropertyElapsedPlaybackTime: ((args["positionMs"] as? NSNumber)?.doubleValue ?? 0) / 1000,
      MPNowPlayingInfoPropertyPlaybackRate: playing ? rate : 0,
      MPNowPlayingInfoPropertyDefaultPlaybackRate: rate,
      MPNowPlayingInfoPropertyMediaType: MPNowPlayingInfoMediaType.video.rawValue,
    ]
    if duration > 0 { info[MPMediaItemPropertyPlaybackDuration] = duration }
    if let artwork { info[MPMediaItemPropertyArtwork] = artwork }
    let center = MPNowPlayingInfoCenter.default()
    center.nowPlayingInfo = info
  }

  private func clear() {
    for (command, token) in targets { command.removeTarget(token) }
    targets.removeAll()
    playing = false
    resumeAfterInterruption = false
    let center = MPNowPlayingInfoCenter.default()
    center.nowPlayingInfo = nil
  }
}


/// iOS AirPlay 通道：用 AVPlayer 播放当前视频，并调用系统 AVRoutePickerView 选择电视或 AirPlay 设备。
/// mpv 自绘画面无法被系统 AirPlay 接管，投屏期间由 AVPlayer 独立播放局域网串流地址。
final class AirPlayController: NSObject, AVRoutePickerViewDelegate {
  private let channel: FlutterMethodChannel
  private var player: AVPlayer?
  private var playerLayer: AVPlayerLayer?
  private var itemStatus: NSKeyValueObservation?
  private var externalStatus: NSKeyValueObservation?
  private var playerStatus: NSKeyValueObservation?
  private var routeObserver: NSObjectProtocol?
  private var overlay: UIView?
  private var playbackFailed = false
  private var lastState: [String: Any] = [:]
  private var desiredRate: Float = 1
  private var pendingPosition: Double = 0

  init(messenger: FlutterBinaryMessenger) {
    channel = FlutterMethodChannel(name: "duanju/airplay", binaryMessenger: messenger)
    super.init()
    channel.setMethodCallHandler { [weak self] call, result in
      guard let self else {
        result(nil)
        return
      }
      let args = call.arguments as? [String: Any] ?? [:]
      switch call.method {
      case "status":
        result(self.snapshot())
      case "play":
        result(self.play(args))
      case "pause":
        self.pause()
        result(nil)
      case "resume":
        self.applyRate(Float(args["rate"] as? Double ?? 1))
        self.notify()
        result(nil)
      case "seek":
        self.seek(args)
        result(nil)
      case "setRate":
        self.applyRate(Float(args["rate"] as? Double ?? 1))
        result(nil)
      case "stop":
        self.stop()
        result(nil)
      case "showRoutePicker":
        self.showRoutePicker()
        result(nil)
      default:
        result(FlutterMethodNotImplemented)
      }
    }
    routeObserver = NotificationCenter.default.addObserver(
      forName: AVAudioSession.routeChangeNotification,
      object: nil,
      queue: .main
    ) { [weak self] _ in self?.notify() }
  }

  deinit {
    if let routeObserver { NotificationCenter.default.removeObserver(routeObserver) }
    stop()
  }

  private var keyWindow: UIWindow? {
    UIApplication.shared.connectedScenes
      .compactMap { $0 as? UIWindowScene }
      .flatMap { $0.windows }
      .first { $0.isKeyWindow }
  }

  private func ensurePlayer() {
    guard player == nil else { return }
    let session = AVAudioSession.sharedInstance()
    try? session.setCategory(.playback, mode: .moviePlayback)
    try? session.setActive(true)
    let p = AVPlayer()
    // 同步播放请求（setRate:time:atHostTime:）要求该属性为 false；
    // 默认 YES 会在 AirPlay 切到外部设备时抛 NSException，导致投屏失败。
    p.automaticallyWaitsToMinimizeStalling = false
    p.allowsExternalPlayback = true
    p.usesExternalPlaybackWhileExternalScreenIsActive = true
    let layer = AVPlayerLayer(player: p)
    layer.frame = CGRect(x: 0, y: 0, width: 1, height: 1)
    layer.opacity = 0
    keyWindow?.layer.addSublayer(layer)
    externalStatus = p.observe(\.isExternalPlaybackActive, options: [.initial, .new]) { [weak self] _, _ in
      self?.notify()
    }
    playerStatus = p.observe(\.timeControlStatus, options: [.new]) { [weak self] _, _ in
      self?.notify()
    }
    player = p
    playerLayer = layer
  }

  private func onMain(_ work: @escaping () -> Void) {
    if Thread.isMainThread {
      work()
    } else {
      DispatchQueue.main.async(execute: work)
    }
  }

  private func pause() {
    desiredRate = 0
    player?.pause()
    notify()
  }

  /// 直接设置 rate：与 setRate(_:time:atHostTime:) 传 .invalid 等价，
  /// 但不走「同步播放请求」路径，避免 automaticallyWaitsToMinimizeStalling 触发 NSException。
  private func applyRate(_ rate: Float) {
    desiredRate = rate
    guard let p = player, p.currentItem?.status == .readyToPlay else {
      notify()
      return
    }
    p.rate = rate
    notify()
  }

  private func applyPlaybackState() {
    guard let p = player, p.currentItem?.status == .readyToPlay else { return }
    let rate = desiredRate
    let position = pendingPosition
    pendingPosition = 0
    guard rate > 0 else { return }
    if position > 0 {
      let target = CMTime(seconds: position, preferredTimescale: 1000)
      Task { @MainActor [weak p] in
        await p?.seek(to: target, toleranceBefore: .zero, toleranceAfter: .zero)
        guard let p, p.currentItem?.status == .readyToPlay else { return }
        p.rate = rate
      }
    } else {
      p.rate = rate
    }
  }

  private func play(_ args: [String: Any]) -> Bool {
    guard let urlString = args["url"] as? String, let url = URL(string: urlString) else {
      return false
    }
    ensurePlayer()
    guard let p = player else { return false }
    itemStatus?.invalidate()
    playbackFailed = false
    desiredRate = Float(args["rate"] as? Double ?? 1)
    pendingPosition = args["position"] as? Double ?? 0
    let item = AVPlayerItem(url: url)
    itemStatus = item.observe(\.status, options: [.new, .initial]) { [weak self] observed, _ in
      guard let self else { return }
      if observed.status == .failed {
        self.playbackFailed = true
        self.notify()
      } else if observed.status == .readyToPlay {
        self.onMain { self.applyPlaybackState() }
      }
    }
    p.replaceCurrentItem(with: item)
    notify()
    return true
  }

  private func seek(_ args: [String: Any]) {
    guard let p = player, let item = p.currentItem else { return }
    let duration = item.duration.isValid && item.duration.isNumeric ? CMTimeGetSeconds(item.duration) : 0
    let current = CMTimeGetSeconds(p.currentTime())
    let target = args["position"] as? Double ?? (current + (args["delta"] as? Double ?? 0))
    let clamped = min(max(target, 0), duration > 0 ? duration : target)
    if item.status != .readyToPlay {
      pendingPosition = clamped
      return
    }
    let targetTime = CMTime(seconds: clamped, preferredTimescale: 1000)
    Task { @MainActor [weak self] in
      await p.seek(to: targetTime, toleranceBefore: .zero, toleranceAfter: .zero)
      self?.notify()
    }
  }

  private func stop() {
    itemStatus?.invalidate()
    itemStatus = nil
    externalStatus?.invalidate()
    externalStatus = nil
    playerStatus?.invalidate()
    playerStatus = nil
    player?.pause()
    player?.replaceCurrentItem(with: nil)
    playerLayer?.removeFromSuperlayer()
    player = nil
    playerLayer = nil
    playbackFailed = false
    desiredRate = 1
    pendingPosition = 0
    dismissOverlay()
    notify()
  }

  private func snapshot() -> [String: Any] {
    let active = player?.isExternalPlaybackActive ?? false
    let playing = player.map { $0.timeControlStatus == .playing } ?? false
    let current = player?.currentTime()
    let position = current.map { $0.isValid ? CMTimeGetSeconds($0) : 0 } ?? 0
    let durationValue = player?.currentItem?.duration
    let duration = durationValue.map { $0.isValid && $0.isNumeric ? CMTimeGetSeconds($0) : 0 } ?? 0
    return [
      "supported": true,
      "active": active,
      "playing": playing,
      "ready": player?.currentItem?.status == .readyToPlay,
      "position": position,
      "duration": duration,
      "failed": playbackFailed,
    ]
  }

  private func notify() {
    if Thread.isMainThread {
      emitState()
    } else {
      DispatchQueue.main.async { [weak self] in self?.emitState() }
    }
  }

  private func emitState() {
    let state = snapshot()
    guard state["active"] as? Bool != lastState["active"] as? Bool ||
          state["playing"] as? Bool != lastState["playing"] as? Bool ||
          state["ready"] as? Bool != lastState["ready"] as? Bool ||
          state["failed"] as? Bool != lastState["failed"] as? Bool else { return }
    lastState = state
    channel.invokeMethod("airplayChanged", arguments: state)
  }

  private func showRoutePicker() {
    guard let window = keyWindow else { return }
    dismissOverlay()
    let dim = UIView(frame: window.bounds)
    dim.backgroundColor = UIColor.black.withAlphaComponent(0.45)
    let card = UIView(frame: CGRect(x: 0, y: 0, width: 280, height: 190))
    card.backgroundColor = .secondarySystemBackground
    card.layer.cornerRadius = 16
    card.center = CGPoint(x: dim.bounds.midX, y: dim.bounds.midY)
    let title = UILabel(frame: CGRect(x: 16, y: 16, width: 248, height: 28))
    title.text = "选择 AirPlay 设备"
    title.textAlignment = .center
    title.font = .boldSystemFont(ofSize: 17)
    card.addSubview(title)
    let picker = AVRoutePickerView(frame: CGRect(x: 20, y: 56, width: 240, height: 48))
    picker.tintColor = .systemRed
    picker.activeTintColor = .systemRed
    picker.delegate = self
    card.addSubview(picker)
    let hint = UILabel(frame: CGRect(x: 16, y: 108, width: 248, height: 36))
    hint.text = "点击上方图标，选择电视或 AirPlay 设备"
    hint.textAlignment = .center
    hint.font = .systemFont(ofSize: 13)
    hint.textColor = .secondaryLabel
    hint.numberOfLines = 2
    card.addSubview(hint)
    let close = UIButton(type: .system)
    close.frame = CGRect(x: 20, y: 148, width: 240, height: 32)
    close.setTitle("取消", for: .normal)
    close.addTarget(self, action: #selector(closePicker), for: .touchUpInside)
    card.addSubview(close)
    dim.addSubview(card)
    window.addSubview(dim)
    overlay = dim
  }

  @objc private func closePicker() {
    dismissOverlay()
  }

  private func dismissOverlay() {
    overlay?.removeFromSuperview()
    overlay = nil
  }

  func routePickerViewDidEndPresentingRoutes(_ routePickerView: AVRoutePickerView) {
    DispatchQueue.main.asyncAfter(deadline: .now() + 0.2) { [weak self] in
      self?.dismissOverlay()
      self?.notify()
    }
  }
}
