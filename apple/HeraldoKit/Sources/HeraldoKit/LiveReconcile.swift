import Foundation

/// Finds the server's Live Activity instances that this device no longer
/// shows. An app update ends the app's activities, and nothing tells the
/// server. A channel instance never fails a push, so the server keeps it
/// `active` and never starts the next link. The app reports each one
/// `ended`; the server then starts a new link with the next content push
/// (docs/api.md, "Live Activities").
public enum LiveReconcile {
    /// A push-to-start this recent may still be on its way to the device:
    /// APNs keeps it for 15 minutes.
    public static let grace: TimeInterval = 15 * 60

    /// The reports to send: instance ids, by the state to report.
    public struct Reports: Equatable, Sendable {
        public var ended: [String] = []
        public var dismissed: [String] = []

        public init(ended: [String] = [], dismissed: [String] = []) {
            self.ended = ended
            self.dismissed = dismissed
        }
    }

    /// The reports for this device's `active` instances, in `active`
    /// activities, that are not in `reported`.
    ///
    /// - `shown`: the instance ids of the local activities still up (active,
    ///   stale or pending). The server has them right; no report.
    /// - `dismissed`: the instance ids of the local activities the person
    ///   removed. Each gets `dismissed`, so the server never starts it again.
    /// - Any other instance is gone from the device, or iOS lists it as
    ///   ended: it gets `ended` once it was requested at least `grace` ago.
    ///   A dismissal made while the app was not running, whose activity iOS
    ///   has already purged, cannot be told apart, and gets `ended` too.
    ///
    /// A `starting` instance is left alone: the server times it out, and a
    /// push-to-start that comes late would bring up a copy.
    public static func reports(activities: [ActivitySummary], device: String, shown: Set<String>,
                               dismissed: Set<String> = [], reported: Set<String> = [], now: Date,
                               grace: TimeInterval = grace) -> Reports {
        var out = Reports()
        for a in activities where a.state == "active" {
            for i in a.instances ?? [] {
                guard i.device == device, i.state == "active",
                      !shown.contains(i.id), !reported.contains(i.id) else { continue }
                if dismissed.contains(i.id) {
                    out.dismissed.append(i.id)
                } else if let requested = i.requestedAt, now.timeIntervalSince(requested) >= grace {
                    out.ended.append(i.id)
                }
            }
        }
        return out
    }
}
