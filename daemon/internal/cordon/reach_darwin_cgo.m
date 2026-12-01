//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <dlfcn.h>
#include <stdlib.h>

#include "reach_darwin_cgo.h"

static int failed(char *err, size_t size, NSString *why) {
	strlcpy(err, why.UTF8String, size);
	return 1;
}

// center draws image's center pixel and reads it back.
static int center(CGImageRef image, int rgb[3], char *err, size_t size) {
	if (image == NULL || CGImageGetWidth(image) == 0 || CGImageGetHeight(image) == 0) {
		return failed(err, size, @"no image");
	}
	unsigned char pixel[4] = {0};
	CGColorSpaceRef space = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
	CGContextRef context = CGBitmapContextCreate(pixel, 1, 1, 8, 4, space, (CGBitmapInfo)kCGImageAlphaPremultipliedLast);
	CGColorSpaceRelease(space);
	if (context == NULL) {
		return failed(err, size, @"no bitmap");
	}
	CGFloat w = CGImageGetWidth(image), h = CGImageGetHeight(image);
	CGContextDrawImage(context, CGRectMake(-w / 2, -h / 2, w, h), image);
	CGContextRelease(context);
	for (int i = 0; i < 3; i++) {
		rgb[i] = pixel[i];
	}
	return 0;
}

// The framework is loaded only when this route is tried, so no other verb of
// the daemon loads it.
int cordon_capture_screenkit(uint32_t window, int rgb[3], char *err, size_t size) {
	@autoreleasepool {
		if (@available(macOS 14.0, *)) {
			if (dlopen("/System/Library/Frameworks/ScreenCaptureKit.framework/ScreenCaptureKit", RTLD_LAZY) == NULL) {
				return failed(err, size, @"no ScreenCaptureKit");
			}
			// Connects to the window server, which the framework asserts on.
			(void)CGMainDisplayID();
			// The work outlives a wait that times out, so what it writes does too.
			NSMutableDictionary *got = [[NSMutableDictionary alloc] init];
			dispatch_semaphore_t done = dispatch_semaphore_create(0);
			void (^finish)(id, NSString *) = ^(id image, NSString *why) {
				@synchronized(got) {
					got[@"image"] = image;
					got[@"error"] = why;
				}
				dispatch_semaphore_signal(done);
			};
			[NSClassFromString(@"SCShareableContent") getShareableContentExcludingDesktopWindows:NO onScreenWindowsOnly:YES
				completionHandler:^(SCShareableContent *content, NSError *error) {
					if (content == nil) {
						finish(nil, error.localizedDescription ?: @"no shareable content");
						return;
					}
					for (SCWindow *candidate in content.windows) {
						if (candidate.windowID != window) {
							continue;
						}
						SCContentFilter *filter = [[NSClassFromString(@"SCContentFilter") alloc] initWithDesktopIndependentWindow:candidate];
						SCStreamConfiguration *configuration = [[NSClassFromString(@"SCStreamConfiguration") alloc] init];
						configuration.width = (size_t)candidate.frame.size.width;
						configuration.height = (size_t)candidate.frame.size.height;
						configuration.showsCursor = NO;
						[NSClassFromString(@"SCScreenshotManager") captureImageWithFilter:filter configuration:configuration
							completionHandler:^(CGImageRef image, NSError *captureError) {
								finish((__bridge id)image, image == NULL ? (captureError.localizedDescription ?: @"no image") : nil);
							}];
						return;
					}
					finish(nil, @"the window isn't shareable");
				}];
			if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 20 * NSEC_PER_SEC)) != 0) {
				return failed(err, size, @"no answer in 20 seconds");
			}
			@synchronized(got) {
				if (got[@"image"] == nil) {
					return failed(err, size, got[@"error"]);
				}
				return center((__bridge CGImageRef)got[@"image"], rgb, err, size);
			}
		}
		return failed(err, size, @"needs macOS 14");
	}
}

// The SDK no longer declares the call, and the system still has it.
int cordon_capture_window_list(uint32_t window, int rgb[3], char *err, size_t size) {
	CGImageRef (*capture)(CGRect, CGWindowListOption, CGWindowID, CGWindowImageOption) = dlsym(RTLD_DEFAULT, "CGWindowListCreateImage");
	if (capture == NULL) {
		return failed(err, size, @"no CGWindowListCreateImage");
	}
	CGImageRef image = capture(CGRectNull, kCGWindowListOptionIncludingWindow, window, kCGWindowImageBoundsIgnoreFraming);
	int status = center(image, rgb, err, size);
	CGImageRelease(image);
	return status;
}

// element is the one element of the stand-in's window, which the caller
// releases. It is found by process, so no other app is asked or changed.
static AXUIElementRef element(int pid, char *err, size_t size) {
	AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
	AXUIElementSetMessagingTimeout(app, 5);
	CFTypeRef windows = NULL, children = NULL;
	AXUIElementRef found = NULL;
	AXError status = AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, &windows);
	if (status == kAXErrorSuccess && CFArrayGetCount(windows) == 1) {
		status = AXUIElementCopyAttributeValue(CFArrayGetValueAtIndex(windows, 0), kAXChildrenAttribute, &children);
	}
	if (status == kAXErrorSuccess && children != NULL && CFArrayGetCount(children) == 1) {
		found = (AXUIElementRef)CFRetain(CFArrayGetValueAtIndex(children, 0));
	} else {
		failed(err, size, [NSString stringWithFormat:@"find the element: AXError %d", status]);
	}
	if (windows != NULL) {
		CFRelease(windows);
	}
	if (children != NULL) {
		CFRelease(children);
	}
	CFRelease(app);
	return found;
}

int cordon_ax_press(int pid, char *err, size_t size) {
	@autoreleasepool {
		AXUIElementRef found = element(pid, err, size);
		if (found == NULL) {
			return 1;
		}
		AXError status = AXUIElementPerformAction(found, kAXPressAction);
		CFRelease(found);
		return status == kAXErrorSuccess ? 0 : failed(err, size, [NSString stringWithFormat:@"press: AXError %d", status]);
	}
}

int cordon_ax_set_value(int pid, const char *text, char *err, size_t size) {
	@autoreleasepool {
		AXUIElementRef found = element(pid, err, size);
		if (found == NULL) {
			return 1;
		}
		AXError status = AXUIElementSetAttributeValue(found, kAXValueAttribute, (__bridge CFTypeRef)@(text));
		CFRelease(found);
		return status == kAXErrorSuccess ? 0 : failed(err, size, [NSString stringWithFormat:@"set the value: AXError %d", status]);
	}
}

// The window server answers for every app's windows, and passes over the ones
// that take no clicks, such as Notification Center's, which covers the screen.
int cordon_front_window(double x, double y, uint32_t *window, char *err, size_t size) {
	@autoreleasepool {
		NSDictionary *session = [(NSDictionary *)CGSessionCopyCurrentDictionary() autorelease];
		if (![session[(NSString *)kCGSessionOnConsoleKey] boolValue]) {
			return failed(err, size, @"the session doesn't hold the console");
		}
		if ([session[@"CGSSessionScreenIsLocked"] boolValue]) {
			return failed(err, size, @"the screen is locked");
		}
		// AppKit's points start at the bottom of the display the menu bar is on.
		NSPoint point = NSMakePoint(x, CGDisplayBounds(CGMainDisplayID()).size.height - y);
		// AppKit answers 0 until the process has an application.
		[NSApplication sharedApplication];
		*window = (uint32_t)[NSWindow windowNumberAtPoint:point belowWindowWithWindowNumber:0];
		return 0;
	}
}

char *cordon_screen_windows(char *err, size_t size) {
	@autoreleasepool {
		NSArray *list = [(NSArray *)CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly, kCGNullWindowID) autorelease];
		if (list == nil) {
			failed(err, size, @"the window server lists no windows");
			return NULL;
		}
		NSMutableArray *windows = [NSMutableArray array];
		for (NSDictionary *info in list) {
			[windows addObject:@{
				@"id": info[(NSString *)kCGWindowNumber] ?: @0,
				@"pid": info[(NSString *)kCGWindowOwnerPID] ?: @0,
				@"owner": info[(NSString *)kCGWindowOwnerName] ?: @"",
			}];
		}
		NSData *body = [NSJSONSerialization dataWithJSONObject:windows options:0 error:NULL];
		if (body == nil) {
			failed(err, size, @"the window list isn't JSON");
			return NULL;
		}
		return strndup(body.bytes, body.length);
	}
}
