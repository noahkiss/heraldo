import Foundation
import UserNotifications

/// The notification categories of approvals.
///
/// The server sends `approval` (one allow and one deny choice) or
/// `approval-choose` (more). The app registers both with generic buttons:
/// Allow, Deny and Open, or Choose. On iOS the notification service
/// extension registers one more category per approval, `approval:<id>`,
/// with the sender's labels, and switches the notification to it. The Mac
/// app has no extension, so a Mac shows the generic buttons.
public enum ApprovalCategories {
    /// The most per-approval categories kept registered. Each new one
    /// replaces the oldest; ids are ULIDs, so they sort by time.
    public static let keep = 24

    /// The generic categories the app registers at launch.
    public static var fixed: [UNNotificationCategory] {
        let allow = UNNotificationAction(identifier: PushCategory.approvalAllowAction, title: "Allow",
                                         options: [.authenticationRequired],
                                         icon: UNNotificationActionIcon(systemImageName: "checkmark.circle"))
        let deny = UNNotificationAction(identifier: PushCategory.approvalDenyAction, title: "Deny",
                                        options: [.authenticationRequired, .destructive],
                                        icon: UNNotificationActionIcon(systemImageName: "xmark.circle"))
        let open = UNNotificationAction(identifier: PushCategory.approvalOpenAction, title: "Open",
                                        options: [.foreground],
                                        icon: UNNotificationActionIcon(systemImageName: "arrow.up.forward.app"))
        let choose = UNNotificationAction(identifier: PushCategory.approvalOpenChooseAction, title: "Choose…",
                                          options: [.foreground],
                                          icon: UNNotificationActionIcon(systemImageName: "list.bullet"))
        return [
            UNNotificationCategory(identifier: PushCategory.approval, actions: [allow, deny, open], intentIdentifiers: []),
            UNNotificationCategory(identifier: PushCategory.approvalChoose, actions: [choose], intentIdentifiers: []),
        ]
    }

    /// The identifier of one approval's own category.
    public static func identifier(_ approvalID: String) -> String {
        PushCategory.approvalCategoryPrefix + approvalID
    }

    /// The order buttons show in: the first allow, the first deny, then
    /// the rest. A banner shows only the first two.
    public static func ordered(_ a: PushApproval) -> [(choice: ApprovalChoice, allows: Bool)] {
        var out: [(ApprovalChoice, Bool)] = []
        if let c = a.allow.first { out.append((c, true)) }
        if let c = a.deny.first { out.append((c, false)) }
        out += a.allow.dropFirst().map { ($0, true) }
        out += a.deny.dropFirst().map { ($0, false) }
        return out
    }

    /// One approval's category: a button per choice, allow choices plain,
    /// deny choices destructive. Every button needs the device unlocked and
    /// answers without opening the app.
    public static func category(for a: PushApproval) -> UNNotificationCategory {
        let actions = ordered(a).map { c in
            UNNotificationAction(identifier: PushCategory.approvalChoicePrefix + c.choice.id, title: c.choice.label,
                                 options: c.allows ? [.authenticationRequired] : [.authenticationRequired, .destructive])
        }
        return UNNotificationCategory(identifier: identifier(a.id), actions: actions, intentIdentifiers: [])
    }

    /// `registered` with `added` put in, keeping only the newest `keep`
    /// per-approval categories. Other categories stay as they are.
    public static func merge(_ registered: Set<UNNotificationCategory>,
                             adding added: [UNNotificationCategory] = []) -> Set<UNNotificationCategory> {
        let addedIDs = Set(added.map(\.identifier))
        var others: [UNNotificationCategory] = []
        var mine: [UNNotificationCategory] = added.filter { $0.identifier.hasPrefix(PushCategory.approvalCategoryPrefix) }
        for c in registered where !addedIDs.contains(c.identifier) {
            if c.identifier.hasPrefix(PushCategory.approvalCategoryPrefix) {
                mine.append(c)
            } else {
                others.append(c)
            }
        }
        others += added.filter { !$0.identifier.hasPrefix(PushCategory.approvalCategoryPrefix) }
        mine.sort { $0.identifier > $1.identifier }
        return Set(others + mine.prefix(keep))
    }
}
