import Foundation

/// Finds the server's Live Activity instances that this device no longer
/// shows. An app update ends the app's activities, and nothing tells the
/// server. A channel instance never fails a push, so the server keeps it
/// `active` and never starts the next link. The app reports each one
/// `ended`; the server then starts a new link with the next content push
/// (docs/api.md, "Live Activities").
public enum LiveReconcile {
    /// A push-to-start this recent may still be on its way to the device.
    public static let grace: TimeInterval = 60

    /// The ids of the instances to report `ended`: this device's `active`
    /// instances with no local activity, requested at least `grace` ago, and
    /// not in `reported`.
    ///
    /// `local` holds the instance ids of the activities ActivityKit lists,
    /// less the ended ones: a dismissed one stays in, and the app reports it
    /// `dismissed` itself.
    /// A `starting` instance is left alone: the server times it out, and a
    /// push-to-start that comes late would bring up a copy.
    public static func toEnd(activities: [ActivitySummary], device: String, local: Set<String>,
                             reported: Set<String> = [], now: Date, grace: TimeInterval = grace) -> [String] {
        var ids: [String] = []
        for a in activities where a.state == "active" {
            for i in a.instances ?? [] {
                guard i.device == device, i.state == "active",
                      !local.contains(i.id), !reported.contains(i.id),
                      let requested = i.requestedAt, now.timeIntervalSince(requested) >= grace
                else { continue }
                ids.append(i.id)
            }
        }
        return ids
    }
}
