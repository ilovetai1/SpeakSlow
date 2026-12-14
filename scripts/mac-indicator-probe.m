// Compile with the production indicator and microphone selection objects.
// The fixture uses only its own panels. No cursor warping or capture session.
#import "../desktop/indicator_darwin.h"
#import "../desktop/microphone_darwin.h"
#import <CoreGraphics/CoreGraphics.h>

static void require(BOOL ok, const char *message) {
  if (!ok) {
    fprintf(stderr, "failed: %s\n", message);
    exit(2);
  }
}
static void printJSON(NSDictionary *d) {
  NSData *data = [NSJSONSerialization dataWithJSONObject:d options:0 error:nil];
  fwrite(data.bytes, 1, data.length, stdout);
  puts("");
}
static void expectFrame(NSPoint cursor, const SSDisplayArea *layout,
                        NSUInteger count, NSRect expected) {
  NSRect actual;
  require(SSIndicatorFrame(cursor, layout, count, &actual) &&
              NSEqualRects(actual, expected),
          "layout position");
}
static void geometry(void) {
  const SSDisplayArea displays[] = {
      {{{0, 0}, {1440, 900}}, {{0, 50}, {1440, 826}}},
      {{{-1920, 0}, {1920, 1080}}, {{-1872, 0}, {1872, 1056}}},
      {{{100, 1000}, {1280, 720}}, {{100, 1040}, {1280, 656}}}};
  expectFrame(NSMakePoint(1, 0), displays, 3, NSMakeRect(608, 74, 224, 44));
  expectFrame(NSMakePoint(-200, 600), displays, 3,
              NSMakeRect(-1048, 24, 224, 44));
  expectFrame(NSMakePoint(120, 1400), displays, 3,
              NSMakeRect(628, 1064, 224, 44));
  expectFrame(NSMakePoint(500, 980), displays, 3,
              NSMakeRect(628, 1064, 224, 44));
  expectFrame(NSMakePoint(500, 980), displays, 1, NSMakeRect(608, 74, 224, 44));
  SSDisplayArea small = {NSMakeRect(0, 0, 100, 55), NSMakeRect(0, 5, 100, 50)};
  expectFrame(NSMakePoint(10, 20), &small, 1, NSMakeRect(0, 11, 100, 44));
  NSRect ignored;
  require(!SSIndicatorFrame(NSZeroPoint, NULL, 0, &ignored), "no displays");
  require(!SSIndicatorFrame(NSMakePoint(NAN, 0), displays, 3, &ignored),
          "invalid cursor");
}
static void microphones(void) {
  NSArray *cases = @[
    @[ @"A", @YES, @YES, @YES, @NO, @[ @"A" ] ],
    @[ @"A", @NO, @YES, @YES, @YES, @[ @"A", @"" ] ],
    @[ @"A", @NO, @NO, @NO, @NO, @[ @"A", @"" ] ],
    @[ @"", @NO, @YES, @YES, @NO, @[ @"" ] ],
    @[ @"", @NO, @NO, @NO, @NO, @[ @"" ] ]
  ];
  for (NSArray *c in cases) {
    NSMutableArray *attempts = [NSMutableArray array];
    BOOL fallback = NO;
    BOOL ok = SSPrepareMicrophone(
        c[0],
        ^BOOL(NSString *uid) {
          [attempts addObject:uid];
          return [uid.length ? c[1] : c[2] boolValue];
        },
        &fallback);
    require(ok == [c[3] boolValue] && fallback == [c[4] boolValue] &&
                [attempts isEqual:c[5]],
            "microphone policy");
  }
}
static void spin(double seconds) {
  NSDate *until = [NSDate dateWithTimeIntervalSinceNow:seconds];
  while (until.timeIntervalSinceNow > 0) {
    [[NSRunLoop mainRunLoop] runMode:NSDefaultRunLoopMode beforeDate:until];
  }
}
static NSWindow *panel(void) {
  for (NSWindow *w in NSApp.windows)
    if ([w.title isEqual:@"SpeakSlow 3 · 工作提示"] && w.visible)
      return w;
  return nil;
}
@interface LayoutFixture : SSWorkIndicator
@property NSPoint cursor;
@property NSRect fixtureArea;
@property BOOL removed;
@property NSUInteger polls;
@end
@implementation LayoutFixture
- (BOOL)currentFrame:(NSRect *)frame {
  self.polls++;
  if (self.removed)
    return NO;
  NSRect area = self.fixtureArea;
  NSRect left, right;
  NSDivideRect(area, &left, &right, floor(NSWidth(area) / 2), NSMinXEdge);
  SSDisplayArea displays[] = {{left, left}, {right, right}};
  return SSIndicatorFrame(self.cursor, displays, 2, frame);
}
@end
static void panelLifecycle(void) {
  [NSApplication sharedApplication];
  [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
  __block int warnings = 0;
  LayoutFixture *indicator =
      [[LayoutFixture alloc] initWithFailureHandler:^(NSString *m) {
        warnings++;
      }];
  NSRect area = NSScreen.screens.firstObject.visibleFrame;
  require(NSWidth(area) > 500, "physical test display");
  indicator.fixtureArea = area;
  indicator.cursor = NSMakePoint(NSMinX(area) + 1, NSMidY(area));
  [indicator showStatus:@"測試"];
  NSWindow *first = panel();
  require(first != nil && !first.canBecomeKeyWindow &&
              !first.canBecomeMainWindow && first.ignoresMouseEvents,
          "nonactivating panel");
  require((first.collectionBehavior &
           NSWindowCollectionBehaviorCanJoinAllSpaces) != 0 &&
              (first.collectionBehavior &
               NSWindowCollectionBehaviorFullScreenAuxiliary) != 0,
          "space policies");
  NSRect initial = first.frame;
  indicator.cursor = NSMakePoint(NSMaxX(area) - 1, NSMidY(area));
  spin(.6);
  require(NSMinX(first.frame) > NSMinX(initial) + 200,
          "poll follows cursor without status event");
  indicator.removed = YES;
  [NSNotificationCenter.defaultCenter
      postNotificationName:NSApplicationDidChangeScreenParametersNotification
                    object:NSApp];
  require(!first.visible, "no usable screen");
  indicator.removed = NO;
  spin(.5);
  require(first.visible, "reconnected layout");
  [first orderOut:nil];
  spin(3.2);
  require(first.visible, "re-show hidden panel");
  [first orderOut:nil];
  spin(3.2);
  NSWindow *rebuilt = panel();
  require(rebuilt && rebuilt != first, "rebuild panel after second loss");
  [rebuilt orderOut:nil];
  spin(3.2);
  require(warnings == 1 && !panel(), "bounded visibility recovery");
  [indicator hide];
  NSUInteger ticks = indicator.polls;
  spin(.5);
  require(indicator.polls == ticks && !panel(), "idle timer cancelled");
  [indicator showStatus:@"再次測試"];
  require(panel() != nil, "restart indicator");
  [indicator hide];
}
static NSDictionary *observe(pid_t owner) {
  // CGWindow bounds use upper-left global points. NSScreen uses lower-left.
  NSArray<NSScreen *> *screens = NSScreen.screens;
  NSScreen *cursorScreen = nil;
  for (NSScreen *s in screens)
    if (NSPointInRect(NSEvent.mouseLocation, s.frame)) {
      cursorScreen = s;
      break;
    }
  require(cursorScreen != nil, "cursor is on a display");
  NSRect visible = cursorScreen.visibleFrame;
  CGFloat expectedX = NSMinX(visible) + round((NSWidth(visible) - 224) / 2);
  CGFloat expectedY =
      NSMaxY(screens.firstObject.frame) - (NSMinY(visible) + 24 + 44);
  NSArray *list = CFBridgingRelease(CGWindowListCopyWindowInfo(
      kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements,
      kCGNullWindowID));
  NSNumber *margin = nil;
  int matches = 0;
  BOOL aligned = NO;
  for (NSDictionary *w in list) {
    if ([w[(__bridge NSString *)kCGWindowOwnerPID] intValue] != owner ||
        [w[(__bridge NSString *)kCGWindowLayer] intValue] !=
            NSStatusWindowLevel)
      continue;
    CGRect b;
    if (!CGRectMakeWithDictionaryRepresentation(
            (__bridge CFDictionaryRef)w[(__bridge NSString *)kCGWindowBounds],
            &b))
      continue;
    if (b.size.width == 224 && b.size.height == 44) {
      matches++;
      margin = @(NSMaxY(screens.firstObject.frame) - CGRectGetMaxY(b) -
                 NSMinY(visible));
      aligned = fabs(b.origin.x - expectedX) <= 1 &&
                fabs(b.origin.y - expectedY) <= 1;
    }
  }
  return @{
    @"physical_displays" : @(screens.count),
    @"bottom_margin_points" : margin ?: NSNull.null,
    @"onscreen_panels" : @(matches),
    @"aligned_to_cursor_display" : @(aligned),
    @"candidate_is_frontmost" :
        @(NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier ==
          owner)
  };
}
int main(int argc, char **argv) {
  @autoreleasepool {
    if (argc == 2 && strcmp(argv[1], "--contracts") == 0) {
      geometry();
      microphones();
      printJSON(
          @{@"synthetic_layout_cases" : @8,
            @"microphone_policy_cases" : @5});
      return 0;
    }
    if (argc == 2) {
      require(atoi(argv[1]) > 0, "candidate process ID");
      printJSON(observe((pid_t)atoi(argv[1])));
      return 0;
    }
    geometry();
    microphones();
    panelLifecycle();
    printJSON(@{
      @"synthetic_layout_cases" : @8,
      @"microphone_policy_cases" : @5,
      @"timer_moves_panel" : @YES,
      @"screen_change_and_reconnect" : @YES,
      @"idle_timer_stopped" : @YES,
      @"nonactivating" : @YES,
      @"visibility_recoveries" : @2,
      @"persistent_failure_reported" : @YES
    });
  }
}
