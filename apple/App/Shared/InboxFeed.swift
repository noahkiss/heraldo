import HeraldoKit
import Observation
import SwiftUI

/// The Inbox's filters and the list they give: the synced cache, or server
/// results while a search or filter is set. The iOS Inbox tab and the Mac
/// window's Inbox and project lists each hold one.
@MainActor
@Observable
final class InboxFeed {
    var query = ""
    var kind: String?
    var source: String?
    /// A hold state, such as held: the triage filter.
    var hold: String?
    /// A project, or `noProject` for the events with none.
    var project: String?
    /// Routine events (passing check-ins, progress, status) stay out unless
    /// this is on, or the kind filter names their kind.
    var showRoutine = false
    /// The Filed list: only the events a delivery setting filed for the
    /// digest or dropped (`hidden=only`), from the server, never cached.
    /// Not saved with the Inbox filter.
    var filed = false
    /// A saved view's id: the server applies its filter, and the filters
    /// set here override the view's.
    var viewID: String?
    /// The server ignored the view: it is older than views.
    private(set) var viewUnsupported = false
    private(set) var results: [Event]?
    private(set) var resultsCursor: String?
    private(set) var searching = false

    var trimmedQuery: String { query.trimmingCharacters(in: .whitespaces) }

    /// Whether the list comes from the server. The synced cache holds no
    /// routine events, so showing them asks the server too.
    var filtering: Bool {
        !trimmedQuery.isEmpty || kind != nil || source != nil || hold != nil || project != nil || viewID != nil
            || showRoutine || filed
    }

    /// Whether a filter other than the project and Filed is set.
    var hasFilterBesidesFiled: Bool { kind != nil || source != nil || hold != nil || showRoutine }

    /// Whether a filter other than the project is set.
    var hasMenuFilter: Bool { hasFilterBesidesFiled || filed }

    /// The routine filter for a server search: routine events stay out
    /// unless they are asked for, by the toggle or by the kind.
    /// A view keeps its own routine filter.
    var routineFilter: EventQuery.Routine? {
        if viewID != nil { return nil }
        return showRoutine || Event.isRoutineKind(kind) ? nil : .exclude
    }

    /// The hidden filter for a server search: filed events stay out of
    /// every list but Filed. A view keeps its own hidden filter; a view
    /// without one leaves filed events out too.
    func hiddenFilter(_ model: AppModel) -> EventQuery.Hidden {
        if filed { return .only }
        guard let viewID else { return .exclude }
        return model.views.first { $0.id == viewID }?.filter.appHidden ?? .exclude
    }

    /// Routine events stay out of the plain list: a check's pings live in
    /// its history on the Check-ins tab, and a Live Activity shows progress.
    func events(_ model: AppModel) -> [Event] {
        let list = filtering ? (results ?? []) : model.cache.events.filter { !$0.isHidden }
        return routineFilter == nil ? list : list.filter { !$0.isRoutine }
    }

    func canLoadMore(_ model: AppModel) -> Bool {
        if filtering { return resultsCursor != nil && (results?.count ?? 0) > 0 }
        return !model.cache.reachedEnd && model.cache.olderCursor != nil && !model.cache.events.isEmpty
    }

    /// Changes whenever the list must be fetched again: the debounce key.
    /// It holds the hidden filter, which a view's filter loaded late changes.
    func searchKey(_ model: AppModel) -> SearchKey {
        SearchKey(query: query, kind: kind, source: source, hold: hold, project: project, showRoutine: showRoutine,
                  filed: filed, viewID: viewID, hidden: hiddenFilter(model))
    }

    func clearMenuFilters() {
        kind = nil
        source = nil
        hold = nil
        showRoutine = false
        filed = false
    }

    func search(_ model: AppModel) async {
        guard filtering, let sync = try? model.sync() else {
            results = nil
            resultsCursor = nil
            return
        }
        searching = true
        defer { searching = false }
        let q = trimmedQuery
        do {
            let page = try await sync.search(q: q.isEmpty ? nil : q, kind: kind, source: source, hold: hold,
                                             project: project, routine: routineFilter, view: viewID,
                                             hidden: hiddenFilter(model))
            results = page.events
            resultsCursor = page.fetchedCount < sync.pageSize ? nil : page.nextCursor
            viewUnsupported = false
        } catch {
            // A view's list never falls back to another list.
            if viewID != nil {
                results = []
                resultsCursor = nil
                viewUnsupported = (error as? HeraldoError) == .unsupported("views")
            }
            model.lastError = error.localizedDescription
        }
    }

    func loadMore(_ model: AppModel) async {
        if filtering {
            guard let sync = try? model.sync(), let before = resultsCursor else { return }
            let q = trimmedQuery
            do {
                let page = try await sync.search(q: q.isEmpty ? nil : q, kind: kind, source: source, hold: hold,
                                                 project: project, routine: routineFilter, view: viewID,
                                                 hidden: hiddenFilter(model), before: before)
                results = (results ?? []) + page.events
                resultsCursor = page.fetchedCount < sync.pageSize ? nil : page.nextCursor
            } catch {
                resultsCursor = nil
            }
        } else {
            await model.loadOlder()
        }
    }

    struct SearchKey: Equatable {
        var query: String
        var kind: String?
        var source: String?
        var hold: String?
        var project: String?
        var showRoutine: Bool
        var filed: Bool
        var viewID: String?
        var hidden: EventQuery.Hidden
    }

    /// The filter set here, over the chosen view's: the filter "Save as
    /// View" stores. The hold filter is not part of a view.
    func viewFilter(_ model: AppModel) -> ViewFilter {
        var f = model.views.first { $0.id == viewID }?.filter ?? ViewFilter()
        if let project { f.project = [project] }
        if let kind { f.kind = kind }
        if let source { f.source = source }
        if !trimmedQuery.isEmpty { f.q = trimmedQuery }
        if viewID == nil {
            f.routine = routineFilter
            // Only Filed saves the field: a server before delivery
            // settings refuses a filter it does not know.
            if filed { f.hidden = .only }
        }
        return f
    }
}

/// The Inbox's filter menu: kind, source, project, hold and routine events.
struct InboxFilterMenu: View {
    @Environment(AppModel.self) private var model
    @Bindable var feed: InboxFeed
    /// Off where the project is already chosen, as in a Mac project list.
    var showsProject = true
    /// Off where the sidebar chooses the view, as on the Mac.
    var showsViews = true
    @State private var naming = false
    /// Whether a choice in the menu saves the Inbox filter, and with or
    /// without the project. Only the Inbox's own menu saves.
    var saves: Saves = .no

    enum Saves { case no, withProject, withoutProject }

    /// A binding that saves the Inbox filter when the person changes it.
    private func bind<T>(_ path: ReferenceWritableKeyPath<InboxFeed, T>) -> Binding<T> {
        Binding(get: { feed[keyPath: path] }, set: { value in
            feed[keyPath: path] = value
            if saves != .no { feed.saveFilter(DisplayPrefs.shared, withProject: saves == .withProject) }
        })
    }

    /// The filled icon: a filter is set. On iOS, Filed has its own
    /// control above the list, so it does not fill the icon.
    private var filled: Bool {
        #if os(iOS)
        let menuFilter = feed.hasFilterBesidesFiled
        #else
        let menuFilter = feed.hasMenuFilter
        #endif
        return menuFilter || (showsProject && feed.project != nil) || (showsViews && feed.viewID != nil)
    }

    var body: some View {
        Menu {
            if showsViews && !model.views.isEmpty {
                Picker("View", selection: $feed.viewID) {
                    Text("No view").tag(String?.none)
                    ForEach(model.views) { v in
                        Label(v.name, systemImage: v.symbol).tag(String?.some(v.id))
                    }
                }
            }
            Picker("Kind", selection: bind(\.kind)) {
                Text("All kinds").tag(String?.none)
                ForEach(Kind.allCases, id: \.self) { Text($0.rawValue.capitalized).tag(String?.some($0.rawValue)) }
            }
            Picker("Source", selection: bind(\.source)) {
                Text("All sources").tag(String?.none)
                ForEach(model.cache.sources, id: \.self) { Text($0).tag(String?.some($0)) }
            }
            if showsProject && !model.projectChoices.isEmpty {
                Picker("Project", selection: bind(\.project)) {
                    Text("All projects").tag(String?.none)
                    ForEach(model.projectChoices, id: \.self) { Text($0).tag(String?.some($0)) }
                    Text("No project").tag(String?.some(noProject))
                }
            }
            Picker("Hold", selection: bind(\.hold)) {
                Text("Any hold").tag(String?.none)
                ForEach(model.cache.holdStates, id: \.self) { Text($0.capitalized).tag(String?.some($0)) }
            }
            Toggle("Show routine events", isOn: bind(\.showRoutine))
            #if os(macOS)
            // On iOS, Filed is the control above the Inbox list.
            Toggle(isOn: $feed.filed) {
                Label("Filed", systemImage: "archivebox")
            }
            #endif
            if model.viewsSupported {
                Divider()
                Button("Save as View…") { naming = true }
                    .disabled(!model.canWrite)
            }
            #if os(macOS)
            Divider()
            Button("Clear filters") {
                feed.clearMenuFilters()
                if saves != .no { feed.saveFilter(DisplayPrefs.shared, withProject: saves == .withProject) }
            }
                .disabled(!feed.hasMenuFilter)
            #endif
        } label: {
            Label("Filter", systemImage: filled ? "line.3.horizontal.decrease.circle.fill"
                  : "line.3.horizontal.decrease.circle")
        }
        .saveViewPrompt(isPresented: $naming) { feed.viewFilter(model) }
    }
}
