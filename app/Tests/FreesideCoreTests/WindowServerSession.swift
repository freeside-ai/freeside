#if os(macOS)
    import CoreGraphics
    import Testing

    extension Trait where Self == ConditionTrait {
        static var needsWindowServerSession: Self {
            .enabled(
                if: CGSessionCopyCurrentDictionary() != nil,
                "needs a window-server session, which the macOS verification room withholds")
        }
    }
#endif
