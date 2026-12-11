import FreesideAPI

package enum TimelineMarker: Hashable, Sendable {
    case digest(String)
    case revision(Int64)
    case unlisted(adoption: Int)

    package init(_ snapshot: Components.Schemas.RunSnapshot) {
        if let digest = snapshot.content_digest {
            self = .digest(digest)
        } else {
            self = .revision(snapshot.as_of_revision)
        }
    }

    package init(_ snapshot: Components.Schemas.TaskSnapshot) {
        if let digest = snapshot.content_digest {
            self = .digest(digest)
        } else {
            self = .revision(snapshot.as_of_revision)
        }
    }
}
