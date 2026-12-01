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
static BOOL standInFocused = NO;

// standInWrite logs one line: word, then text in hex when there is any.
static void standInWrite(const char *word, NSString *text) {
	NSData *data = [text dataUsingEncoding:NSUTF8StringEncoding];
	const unsigned char *bytes = data.bytes;
	NSMutableString *line = [NSMutableString stringWithUTF8String:word];
	for (NSUInteger i = 0; i < data.length; i++) {
		[line appendFormat:@"%02x", bytes[i]];
	}
	[line appendString:@"\n"];
	dprintf(standInLog, "%s", line.UTF8String);
}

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
// An accessibility client finds one element, which it can press and set.
- (BOOL)isAccessibilityElement {
	return YES;
}
- (NSAccessibilityRole)accessibilityRole {
	return NSAccessibilityButtonRole;
}
- (BOOL)isAccessibilityEnabled {
	return YES;
}
- (id)accessibilityValue {
	return @"";
}
- (void)setAccessibilityValue:(id)value {
	if ([value isKindOfClass:[NSString class]]) {
		standInWrite("value ", value);
	}
}
- (BOOL)accessibilityPerformPress {
	standInWrite("press", nil);
	return YES;
}
- (void)mouseDown:(NSEvent *)event {
	standInWrite("mouse", nil);
	standInClicked = YES;
	[NSApp activateIgnoringOtherApps:YES];
	[self.window makeKeyAndOrderFront:nil];
}
- (void)keyDown:(NSEvent *)event {
	standInWrite("key ", event.characters);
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
			BOOL focused = NSApp.isActive && window.isKeyWindow;
			if (focused != standInFocused) {
				standInFocused = focused;
				standInWrite(focused ? "focus" : "blur", nil);
			}
			// A click counts only once the keyboard is this window's, so
			// whoever types after reading the log types here.
			if (standInClicked && !standInLogged && focused) {
				standInLogged = YES;
				dprintf(standInLog, "click\n");
			}
		}];
		[NSApp run];
	}
	return 1;
}

// Nothing routes an event that goes straight to a process, so it has to name
// its window and its point there. The window-under-the-pointer fields don't:
// AppKit reads window 0 from them and drops the event. AppKit's own
// constructor sets both, and takes a point in a window it doesn't know as the
// screen's, so the distance from the window's top is given from the screen's.
CGEventRef cordon_window_click(CGEventType type, unsigned window, double side) {
	@autoreleasepool {
		// AppKit needs an application before it makes events.
		[NSApplication sharedApplication];
		NSPoint point = NSMakePoint(side / 2, CGDisplayBounds(CGMainDisplayID()).size.height - side / 2);
		NSEvent *event = [NSEvent mouseEventWithType:(NSEventType)type
			location:point
			modifierFlags:0
			timestamp:NSProcessInfo.processInfo.systemUptime
			windowNumber:(NSInteger)window
			context:nil
			eventNumber:0
			clickCount:type == kCGEventMouseMoved ? 0 : 1
			pressure:type == kCGEventLeftMouseDown ? 1 : 0];
		CGEventRef made = event.CGEvent;
		return made == NULL ? NULL : (CGEventRef)CFRetain(made);
	}
}
