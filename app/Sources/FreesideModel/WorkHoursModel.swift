import Foundation
import FreesideAPI
import Observation

@MainActor
@Observable
package final class WorkHoursModel {
    package enum LoadState: Equatable {
        case loading
        case loaded(Components.Schemas.WorkHours)
        case failed(String)
    }

    package enum Display: Equatable {
        case loading
        case loaded(WorkHoursChart)
        case failed(String)
    }

    private struct Request: Equatable {
        let period: WorkHoursPeriod
        let timeZone: String
        let projectID: String?
    }

    package private(set) var loadState: LoadState = .loading
    package private(set) var periodsBack = 0

    static let loadFailureMessage = "Couldn't load the hours. Check the connection to the daemon and try again."

    private let coordinator: SyncCoordinator
    private let now: @MainActor () -> Date
    private var loadGeneration = 0
    private var loadedRequest: Request?

    package init(coordinator: SyncCoordinator, now: @escaping @MainActor () -> Date = { Date() }) {
        self.coordinator = coordinator
        self.now = now
    }

    package var canGoLater: Bool { periodsBack > 0 }

    package func period(in timeZone: TimeZone) -> WorkHoursPeriod {
        WorkHoursPeriod(endingOn: CalendarDate(containing: now(), in: timeZone), periodsBack: periodsBack)
    }

    package func earlier() { periodsBack += 1 }

    package func later() { periodsBack = max(0, periodsBack - 1) }

    package var display: Display {
        switch loadState {
        case .loading: .loading
        case .failed(let message): .failed(message)
        case .loaded(let hours):
            WorkHoursChart(hours, tasks: coordinator.tasks).map(Display.loaded)
                ?? .failed(Self.loadFailureMessage)
        }
    }

    package func load(timeZone: TimeZone, projectID: String?) async {
        let request = Request(period: period(in: timeZone), timeZone: timeZone.identifier, projectID: projectID)
        loadGeneration += 1
        let generation = loadGeneration
        if loadedRequest != request {
            loadState = .loading
            loadedRequest = nil
        }
        do {
            let output = try await coordinator.store.client.getWorkHours(
                query: .init(
                    from: request.period.first.text, days: WorkHoursPeriod.length, time_zone: request.timeZone,
                    project_id: projectID))
            guard generation == loadGeneration else { return }
            guard case .ok(let ok) = output else { return fail() }
            let hours = try ok.body.json
            guard WorkHoursChart(hours, tasks: []) != nil else { return fail() }
            loadState = .loaded(hours)
            loadedRequest = request
        } catch {
            guard generation == loadGeneration, !(error is CancellationError), !Task.isCancelled else { return }
            fail()
        }
    }

    private func fail() {
        loadState = .failed(Self.loadFailureMessage)
        loadedRequest = nil
    }
}
