//go:build darwin && cgo

#import <AppKit/AppKit.h>
#include <stdio.h>
#include <unistd.h>

#include "standin_darwin_cgo.h"

// The stand-in's window and what reached it. All of it lives on the main
// thread.
static int standInLog = -1;
static BOOL standInClicked = NO;
static BOOL standInLogged = NO;
static BOOL standInShown = NO;

@interface CordonStandInWindow : NSWindow
@end

@implementation CordonStandInWindow
// A borderless window otherwise refuses the keyboard.
- (BOOL)canBecomeKeyWindow {
	return YES;
}
@end

@interface CordonStandInView : NSView
@end

@implementation CordonStandInView
- (BOOL)acceptsFirstResponder {
	return YES;
}
// The click that activates the app is the one click it gets.
- (BOOL)acceptsFirstMouse:(NSEvent *)event {
	return YES;
}
- (void)mouseDown:(NSEvent *)event {
	standInClicked = YES;
	[NSApp activateIgnoringOtherApps:YES];
	[self.window makeKeyAndOrderFront:nil];
}
- (void)keyDown:(NSEvent *)event {
	NSData *key = [event.characters dataUsingEncoding:NSUTF8StringEncoding];
	const unsigned char *bytes = key.bytes;
	NSMutableString *line = [NSMutableString stringWithString:@"key "];
	for (NSUInteger i = 0; i < key.length; i++) {
		[line appendFormat:@"%02x", bytes[i]];
	}
	[line appendString:@"\n"];
	dprintf(standInLog, "%s", line.UTF8String);
}
@end

// standInBounds reads window's frame from the window server, in the global
// display points events are posted in, once it is on screen.
static BOOL standInBounds(NSWindow *window, CGRect *bounds) {
	CFArrayRef list = CGWindowListCopyWindowInfo(kCGWindowListOptionIncludingWindow, (CGWindowID)window.windowNumber);
	if (list == NULL) {
		return NO;
	}
	BOOL found = NO;
	for (NSDictionary *info in (__bridge NSArray *)list) {
		if (![info[(__bridge id)kCGWindowIsOnscreen] boolValue]) {
			continue;
		}
		found = CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)info[(__bridge id)kCGWindowBounds], bounds);
	}
	CFRelease(list);
	return found;
}

int cordon_stand_in(int log, int red, int green, int blue, double side) {
	@autoreleasepool {
		standInLog = log;
		[NSApplication sharedApplication];
		// No Dock icon and no menu bar; its window still takes the keyboard.
		[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
		NSScreen *screen = NSScreen.screens.firstObject;
		if (screen == nil) {
			fprintf(stderr, "the session has no screen\n");
			return 1;
		}
		NSRect frame = NSMakeRect(NSMidX(screen.frame) - side / 2, NSMidY(screen.frame) - side / 2, side, side);
		CordonStandInWindow *window = [[CordonStandInWindow alloc] initWithContentRect:frame
			styleMask:NSWindowStyleMaskBorderless
			backing:NSBackingStoreBuffered
			defer:NO];
		window.releasedWhenClosed = NO;
		window.backgroundColor = [NSColor colorWithSRGBRed:red / 255.0 green:green / 255.0 blue:blue / 255.0 alpha:1];
		window.opaque = YES;
		window.hasShadow = NO;
		// Above every other app's window, so the click lands here.
		window.level = CGShieldingWindowLevel();
		window.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary;
		window.contentView = [[CordonStandInView alloc] initWithFrame:NSMakeRect(0, 0, side, side)];
		[window makeFirstResponder:window.contentView];
		[window orderFrontRegardless];
		[NSTimer scheduledTimerWithTimeInterval:0.02 repeats:YES block:^(NSTimer *timer) {
			CGRect bounds;
			if (!standInShown && standInBounds(window, &bounds)) {
				standInShown = YES;
				printf("window %u %d %d\n", (unsigned)window.windowNumber, (int)CGRectGetMidX(bounds), (int)CGRectGetMidY(bounds));
				fflush(stdout);
			}
			// A click counts only once the keyboard is this window's, so
			// whoever types after reading the log types here.
			if (standInClicked && !standInLogged && NSApp.isActive && window.isKeyWindow) {
				standInLogged = YES;
				dprintf(standInLog, "click\n");
			}
		}];
		[NSApp run];
	}
	return 1;
}
