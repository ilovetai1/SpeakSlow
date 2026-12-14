#import "indicator_darwin.h"
#import <CoreGraphics/CoreGraphics.h>
#import <math.h>

static BOOL usable(NSRect frame) {
  return isfinite(NSMinX(frame)) && isfinite(NSMinY(frame)) &&
         isfinite(NSMaxX(frame)) && isfinite(NSMaxY(frame)) &&
         frame.size.width > 0 && frame.size.height > 0;
}

BOOL SSIndicatorFrame(NSPoint cursor, const SSDisplayArea *areas,
                      NSUInteger count, NSRect *result) {
  if (!isfinite(cursor.x) || !isfinite(cursor.y))
    return NO;
  CGFloat nearest = INFINITY;
  NSRect work = NSZeroRect;
  for (NSUInteger i = 0; i < count; i++) {
    NSRect bounds = areas[i].frame;
    if (!usable(bounds) || !usable(areas[i].visible))
      continue;
    if (NSPointInRect(cursor, bounds)) {
      work = areas[i].visible;
      break;
    }
    CGFloat dx =
        MAX(0, MAX(NSMinX(bounds) - cursor.x, cursor.x - NSMaxX(bounds)));
    CGFloat dy =
        MAX(0, MAX(NSMinY(bounds) - cursor.y, cursor.y - NSMaxY(bounds)));
    CGFloat distance = dx * dx + dy * dy;
    if (distance < nearest) {
      nearest = distance;
      work = areas[i].visible;
    }
  }
  if (NSIsEmptyRect(work))
    return NO;
  CGFloat width = MIN(224, NSWidth(work)), height = MIN(44, NSHeight(work));
  *result = NSMakeRect(NSMinX(work) + round((NSWidth(work) - width) / 2),
                       NSMinY(work) + MIN(24, NSHeight(work) - height), width,
                       height);
  return YES;
}

@interface SSIndicatorPanel : NSPanel
@end
@implementation SSIndicatorPanel
- (BOOL)canBecomeKeyWindow {
  return NO;
}
- (BOOL)canBecomeMainWindow {
  return NO;
}
@end

@implementation SSWorkIndicator {
  SSIndicatorPanel *_panel;
  NSTextField *_label;
  NSTimer *_timer;
  void (^_failure)(NSString *);
  NSTimeInterval _lastCheck;
  NSUInteger _misses, _recoveries;
  BOOL _reported;
  BOOL _placementMissing;
  BOOL _placed;
  NSRect _desiredFrame;
}

- (instancetype)initWithFailureHandler:(void (^)(NSString *))handler {
  self = [super init];
  if (self)
    _failure = [handler copy];
  return self;
}

- (void)createPanel {
  _panel = [[SSIndicatorPanel alloc]
      initWithContentRect:NSMakeRect(0, 0, 224, 44)
                styleMask:NSWindowStyleMaskBorderless |
                          NSWindowStyleMaskNonactivatingPanel
                  backing:NSBackingStoreBuffered
                    defer:NO];
  _panel.releasedWhenClosed = NO;
  _placed = NO;
  _panel.title = @"SpeakSlow 3 · 工作提示";
  _panel.level = NSStatusWindowLevel;
  _panel.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces |
                              NSWindowCollectionBehaviorFullScreenAuxiliary |
                              NSWindowCollectionBehaviorIgnoresCycle;
  _panel.hidesOnDeactivate = NO;
  _panel.ignoresMouseEvents = YES;
  _panel.opaque = NO;
  _panel.backgroundColor = NSColor.clearColor;
  NSView *content = [[NSView alloc] initWithFrame:_panel.contentView.bounds];
  if (@available(macOS 26.0, *)) {
    // Let AppKit adapt the single, noninteractive material to accessibility
    // preferences. There are no custom animations or idle display links.
    NSGlassEffectView *glass = [[NSGlassEffectView alloc] initWithFrame:content.bounds];
    glass.cornerRadius = NSHeight(content.bounds) / 2;
    glass.contentView = content;
    _panel.contentView = glass;
  } else {
    _panel.opaque = YES;
    _panel.backgroundColor = NSColor.windowBackgroundColor;
    _panel.contentView = content;
  }
  _label = [NSTextField labelWithString:@""];
  _label.font = [NSFont systemFontOfSize:13 weight:NSFontWeightMedium];
  _label.lineBreakMode = NSLineBreakByTruncatingTail;
  _label.frame = NSMakeRect(10, 13, 204, 18);
  _label.alignment = NSTextAlignmentCenter;
  _label.autoresizingMask =
      NSViewWidthSizable | NSViewMinYMargin | NSViewMaxYMargin;
  [content addSubview:_label];
}

- (BOOL)currentFrame:(NSRect *)frame {
  NSArray<NSScreen *> *screens = NSScreen.screens;
  NSMutableData *layout =
      [NSMutableData dataWithLength:screens.count * sizeof(SSDisplayArea)];
  SSDisplayArea *areas = layout.mutableBytes;
  for (NSUInteger i = 0; i < screens.count; i++)
    areas[i] = (SSDisplayArea){screens[i].frame, screens[i].visibleFrame};
  return SSIndicatorFrame(NSEvent.mouseLocation, areas, screens.count, frame);
}
- (BOOL)place:(BOOL)show {
  NSRect frame;
  if (![self currentFrame:&frame]) {
    if (!_placementMissing) {
      [_panel orderOut:nil];
      _placementMissing = YES;
    }
    return NO;
  }
  if (_placementMissing) {
    show = YES;
    _placementMissing = NO;
  }
  if (!_placed || !NSEqualRects(frame, _desiredFrame) ||
      (show && !NSEqualRects(frame, _panel.frame))) {
    _placed = YES;
    _desiredFrame = frame;
    [_panel setFrame:frame display:NO];
    show = YES;
  }
  if (show)
    [_panel orderFrontRegardless];
  return YES;
}

- (void)screenChanged:(NSNotification *)note {
  if (_timer)
    [self place:YES];
}

- (void)tick:(NSTimer *)timer {
  if (timer != _timer)
    return;
  BOOL positioned = [self place:NO];
  NSTimeInterval now = NSProcessInfo.processInfo.systemUptime;
  if (now - _lastCheck < 1.2)
    return;
  _lastCheck = now;
  NSArray *windows = positioned ? CFBridgingRelease(CGWindowListCopyWindowInfo(
                                      kCGWindowListOptionIncludingWindow,
                                      (CGWindowID)_panel.windowNumber))
                                : nil;
  if ([windows.firstObject[(__bridge NSString *)kCGWindowIsOnscreen]
          boolValue]) {
    _misses = 0;
    if (_reported) {
      _reported = NO;
      _failure(nil);
    }
    return;
  }
  if (_reported)
    return;
  if (++_misses < 2)
    return;
  _misses = 0;
  if (!positioned || _recoveries >= 2) {
    _reported = YES;
    _failure(positioned ? @"工作仍在進行，macOS 無法顯示工作提示"
                        : @"工作仍在進行，目前沒有可用的螢幕工作區");
    return;
  }
  if (++_recoveries == 2) {
    NSString *text = _label.stringValue;
    [_panel close];
    [self createPanel];
    _label.stringValue = text;
  }
  [self place:YES];
}

- (void)showStatus:(NSString *)text {
  if (!_panel)
    [self createPanel];
  _label.stringValue = text;
  if (_timer) {
    [self place:NO];
    return;
  }
  [self place:YES];
  _lastCheck = NSProcessInfo.processInfo.systemUptime;
  _timer = [NSTimer timerWithTimeInterval:.25
                                   target:self
                                 selector:@selector(tick:)
                                 userInfo:nil
                                  repeats:YES];
  [[NSRunLoop mainRunLoop] addTimer:_timer forMode:NSRunLoopCommonModes];
  [[NSNotificationCenter defaultCenter]
      addObserver:self
         selector:@selector(screenChanged:)
             name:NSApplicationDidChangeScreenParametersNotification
           object:nil];
}

- (void)hide {
  [_timer invalidate];
  _timer = nil;
  [[NSNotificationCenter defaultCenter]
      removeObserver:self
                name:NSApplicationDidChangeScreenParametersNotification
              object:nil];
  [_panel close];
  _panel = nil;
  _label = nil;
  _misses = 0;
  _recoveries = 0;
  _reported = NO;
  _placed = NO;
  _placementMissing = NO;
}
@end
