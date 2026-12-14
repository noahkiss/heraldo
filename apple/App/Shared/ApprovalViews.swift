import HeraldoKit
import SwiftUI

/// An approval on its event: the state, and while it is open every choice
/// as a button, with an optional note for the sender. iOS and macOS show
/// the full list here; a notification shows at most a few buttons.
struct ApprovalSection: View {
    @Environment(AppModel.self) private var model
    let approval: Approval
    @State private var note = ""
    @State private var sending: String?
    @State private var error: String?

    private var live: Approval { model.live(approval) }

    var body: some View {
        let a = live
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 6) {
                Image(systemName: icon(a))
                    .foregroundStyle(tint(a))
                Text(a.outcomeText).font(.headline)
            }
            if let expires = a.expiresAt, a.isOpen() {
                Text("Expires \(expires, format: .relative(presentation: .named))")
                    .font(.footnote).foregroundStyle(.secondary)
            }
            if let answer = a.answer {
                if let note = answer.note, !note.isEmpty {
                    Text(note).font(.callout).textSelection(.enabled)
                }
                if let at = answer.at {
                    Text("\(answer.by == "timeout" ? "At expiry" : "Answered"), \(at, format: .dateTime.day().month().hour().minute())")
                        .font(.footnote).foregroundStyle(.secondary)
                }
            }
            if a.isOpen() {
                if model.canWrite {
                    choices(a)
                    TextField("Note for the sender (optional)", text: $note, axis: .vertical)
                        .textFieldStyle(.roundedBorder)
                        .lineLimit(1...4)
                } else {
                    Text("Add a write token in Settings to answer.")
                        .font(.footnote).foregroundStyle(.secondary)
                }
            }
            if let error {
                Text(error).font(.footnote).foregroundStyle(.red)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.quaternary.opacity(0.5), in: .rect(cornerRadius: 10))
        .task(id: approval.id) { await model.reload(approval) }
    }

    /// Allow choices first, as prominent buttons; deny choices after, as
    /// destructive ones.
    private func choices(_ a: Approval) -> some View {
        ViewThatFits(in: .horizontal) {
            HStack { buttons(a) }
            VStack(alignment: .leading) { buttons(a) }
        }
        .disabled(sending != nil)
    }

    @ViewBuilder
    private func buttons(_ a: Approval) -> some View {
        ForEach(a.allow) { c in
            Button { answer(a, c) } label: { label(c, systemImage: "checkmark") }
                .buttonStyle(.borderedProminent)
        }
        ForEach(a.deny) { c in
            Button(role: .destructive) { answer(a, c) } label: { label(c, systemImage: "xmark") }
                .buttonStyle(.bordered)
        }
    }

    private func label(_ c: ApprovalChoice, systemImage: String) -> some View {
        HStack(spacing: 4) {
            if sending == c.id { ProgressView().controlSize(.small) } else { Image(systemName: systemImage) }
            Text(c.label)
        }
    }

    private func answer(_ a: Approval, _ c: ApprovalChoice) {
        Task {
            sending = c.id
            defer { sending = nil }
            do {
                try await model.answer(a, choice: c.id, note: note)
                error = nil
                note = ""
            } catch let e as HeraldoError where e.status == 409 {
                error = "Already answered or expired."
                await model.reload(a)
            } catch {
                self.error = error.localizedDescription
            }
        }
    }

    private func icon(_ a: Approval) -> String {
        switch (a.state, a.answer?.allows) {
        case (_, true?): return "checkmark.circle.fill"
        case (_, false?): return "xmark.circle.fill"
        case (Approval.expired, nil): return "clock.badge.xmark"
        default: return "questionmark.circle.fill"
        }
    }

    private func tint(_ a: Approval) -> Color {
        switch (a.state, a.answer?.allows) {
        case (_, true?): return .green
        case (_, false?): return .red
        case (Approval.expired, nil): return .secondary
        default: return .orange
        }
    }
}
