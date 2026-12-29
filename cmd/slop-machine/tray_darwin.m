#import <Cocoa/Cocoa.h>
#include "_cgo_export.h"

static NSURL *place; // the app's, also after it was moved

@interface Icon : NSObject <NSApplicationDelegate>
@end

@implementation Icon
- (void)open {
  iconOpens();
}

// With its icon the app counts as running, so macOS comes here when it is
// opened once more.
- (BOOL)applicationShouldHandleReopen:(NSApplication *)app hasVisibleWindows:(BOOL)visible {
  iconStartsAgain((char *)(place.path ?: @"").UTF8String);
  return NO;
}

// The menu asks this, and macOS when the operator signs out or shuts down. It
// waits until the app has ended by itself.
- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)app {
  iconStops();
  return NSTerminateLater;
}
@end

static Icon *icon;
static NSStatusItem *item;
static id<NSObject> awake;

bool hasScreen(void) {
  CFDictionaryRef session = CGSessionCopyCurrentDictionary();
  if (session) CFRelease(session);
  return session != NULL;
}

void runIcon(const void *picture, int size, const char *opens, const char *stops) {
  @autoreleasepool {
    NSApplication *app = NSApplication.sharedApplication;
    app.delegate = icon = [Icon new];
    place = NSBundle.mainBundle.bundleURL.fileReferenceURL;
    [app setActivationPolicy:NSApplicationActivationPolicyAccessory];
    [app disableRelaunchOnLogin]; // Start on login does that
    // macOS slows down an app without a window, and this one has work to do.
    awake = [NSProcessInfo.processInfo beginActivityWithOptions:NSActivityUserInitiatedAllowingIdleSystemSleep reason:@"It serves its page and its agents"];

    NSImage *image = [[NSImage alloc] initWithData:[NSData dataWithBytes:picture length:size]];
    image.size = NSMakeSize(21, 18);
    image.template = YES;
    item = [NSStatusBar.systemStatusBar statusItemWithLength:NSVariableStatusItemLength];
    item.button.image = image;
    item.button.toolTip = @"Slop Machine";
    item.menu = [NSMenu new];
    [item.menu addItemWithTitle:@(opens) action:@selector(open) keyEquivalent:@""].target = icon;
    [item.menu addItem:NSMenuItem.separatorItem];
    [item.menu addItemWithTitle:@(stops) action:@selector(terminate:) keyEquivalent:@""].target = app;
  }
  [NSApp run];
}

void removeIcon(void) {
  dispatch_async(dispatch_get_main_queue(), ^{ [NSStatusBar.systemStatusBar removeStatusItem:item]; });
}
