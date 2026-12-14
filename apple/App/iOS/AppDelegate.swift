import HeraldoKit
import UIKit
import UserNotifications

final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    func application(_ application: UIApplication,
                     didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil) -> Bool {
        UNUserNotificationCenter.current().delegate = self
        let push = PushManager.shared
        AppModel.shared.onBadge = { push.setBadge($0) }
        AppModel.shared.onCredentialsChanged = {
            push.credentialsChanged()
            AppSync.shared.credentialsChanged()
        }
        push.start()
        LiveActivities.shared.start()
        // Asleep until the scene is active: HeraldoApp wakes it.
        AppSync.shared.start(awake: false)
        return true
    }

    func application(_ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data) {
        PushManager.shared.didRegister(token: deviceToken)
    }

    func application(_ application: UIApplication, didFailToRegisterForRemoteNotificationsWithError error: Error) {
        PushManager.shared.didFail(error)
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                            withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        // A push in the foreground: show it, and sync, since it means something new.
        // A push with a key also removes the notifications of that key it supersedes.
        Task { @MainActor in AppSync.shared.driver?.hint() }
        if let info = PushInfo(userInfo: notification.request.content.userInfo) {
            let id = notification.request.identifier
            Task { await Superseded.remove(for: info, keeping: id) }
        }
        completionHandler([.banner, .list, .sound])
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                            withCompletionHandler completionHandler: @escaping () -> Void) {
        // A button without .foreground runs in the background: ask for
        // background time, so the request is not cut off by a suspension.
        // An answer the request does not deliver stays queued
        // (PushManager.flushPendingAnswers).
        let action = response.actionIdentifier
        log.info("push: response \(action, privacy: .public) received")
        Task { @MainActor in
            let app = UIApplication.shared
            var background = UIBackgroundTaskIdentifier.invalid
            background = app.beginBackgroundTask(withName: "notification-response") {
                log.error("push: background time ran out for \(action, privacy: .public)")
                app.endBackgroundTask(background)
                background = .invalid
            }
            log.info("push: response \(action, privacy: .public) handling")
            await PushManager.shared.handle(response)
            log.info("push: response \(action, privacy: .public) done")
            completionHandler()
            if background != .invalid { app.endBackgroundTask(background) }
        }
    }
}
