// xcrun clang -fobjc-arc -framework AppKit -framework CoreText scripts/mac-controls-probe.m \
//     desktop/controls_darwin.m -o /tmp/controls-probe
// Run with a writable directory to save optional, synthetic offscreen previews.
#import "../desktop/controls_darwin.h"

static void require(BOOL ok, NSString *what) {
  if (!ok) {
    fprintf(stderr, "failed: %s\n", what.UTF8String);
    exit(1);
  }
}

static void preview(NSView *view, NSString *directory, NSString *name) {
  if (!directory && ![view isKindOfClass:SSSettingsView.class])
    return;
  [view layoutSubtreeIfNeeded];
  NSView *frame = view.window.contentView.superview;
  NSBitmapImageRep *bitmap =
      [frame bitmapImageRepForCachingDisplayInRect:frame.bounds];
  [frame cacheDisplayInRect:frame.bounds toBitmapImageRep:bitmap];
  if ([view isKindOfClass:SSSettingsView.class]) {
    // Sample the empty sidebar below navigation, away from rounded corners.
    NSColor *background = [bitmap colorAtX:bitmap.pixelsWide / 10 y:bitmap.pixelsHigh * 4 / 5];
    require(background.alphaComponent == 1, @"wallpaper visible through settings sidebar");
  }
  if (!directory)
    return;
  NSData *png = [bitmap representationUsingType:NSBitmapImageFileTypePNG
                                     properties:@{}];
  require([png writeToFile:[directory stringByAppendingPathComponent:name]
                atomically:YES],
          @"preview");
}

static void exercise(NSString *appearance, NSString *directory) {
  @autoreleasepool {
    NSMenu *menu = SSStatusMenu(NSApp);
    NSArray *titles = @[@"控制面板", @"設定…", @"結束"];
    NSArray *menuActions = @[@"showControls:", @"showSettings:", @"quit:"];
    require(menu.numberOfItems == titles.count, @"status menu size");
    for (NSInteger i = 0; i < menu.numberOfItems; i++) {
      NSMenuItem *item = [menu itemAtIndex:i];
      require([item.title isEqual:titles[i]] && item.target == NSApp &&
              item.action == NSSelectorFromString(menuActions[i]), @"status menu action");
    }
    require([menu.itemArray[1].keyEquivalent isEqual:@","], @"settings shortcut");
    SSControlsView *view = [[SSControlsView alloc] initWithTarget:NSApp];
    NSWindow *window = [[NSWindow alloc]
        initWithContentRect:view.bounds
                  styleMask:NSWindowStyleMaskBorderless
                    backing:NSBackingStoreBuffered
                      defer:NO];
    window.releasedWhenClosed = NO;
    window.appearance = [NSAppearance appearanceNamed:appearance];
    window.title = @"SpeakSlow 3 · 語音輸入";
    window.opaque = NO;
    window.backgroundColor = NSColor.clearColor;
    window.contentView = view;
    [view showStatus:@"就緒"];
    view.shortcutHint.stringValue =
        @"點擊麥克風或按 右 Option 開始錄音";
    [view showStats:18 characters:526];
    SSSettingsView *settings = [[SSSettingsView alloc] initWithTarget:NSApp];
    require([settings.mode.selectedItem.representedObject isEqual:@"dictation"] &&
            [[settings.mode.itemArray valueForKey:@"representedObject"]
                isEqual:@[@"dictation", @"accurate", @"responsive"]], @"Apple mode order");
    settings.shortcutSwitch.state = NSControlStateValueOn;
    settings.pasteSwitch.state = NSControlStateValueOn;
    [settings.shortcutPicker addItemWithTitle:@"右 Option"];
    [settings.micPicker addItemWithTitle:@"系統預設"];
    [settings showMicrophoneAccess:@"已允許" accessibility:YES];
    [view showResult:@"" provisional:NO];
    NSButton *copyButton = nil, *pasteButton = nil;
    NSMutableSet *actions = [NSMutableSet set];
    for (NSView *element in view.subviews) {
      require(NSContainsRect(view.bounds, element.frame),
              @"outside control frame");
      require(![element isKindOfClass:NSScrollView.class],
              @"eager text system");
      if ([element isKindOfClass:NSButton.class]) {
        NSButton *control = (NSButton *)element;
        if ([control.title isEqual:@"複製結果"])
          copyButton = control;
        if (control.action == NSSelectorFromString(@"pasteResult:")) pasteButton = control;
        require(control.action && control.target == NSApp, @"button not wired");
        [actions addObject:NSStringFromSelector(control.action)];
      }
    }
    require(copyButton && !copyButton.enabled, @"empty copy");
    require([actions containsObject:@"showSettings:"] &&
            ![actions containsObject:@"read:"] &&
            ![actions containsObject:@"outputChanged:"], @"minimal controls");
    require(settings.switches.count >= 8 && settings.mode.numberOfItems == 3, @"preferences");
    require(pasteButton && pasteButton.hidden && !pasteButton.enabled, @"empty paste");
    require(actions.count == 11,
            [NSString stringWithFormat:@"actions: %@", actions]);
    preview(view, directory,
            [appearance stringByAppendingString:@"-ready.png"]);
    NSString *text = @"下週三的討論改到下午三點。請把這次會議的重點整理成一頁，"
                     @"讓大家會前先看。";
    view.cancelButton.hidden = NO;
    [view updateRecording:YES];
    [view showStatus:@"錄音中"];
    require(view.shortcutHint.hidden, @"idle instructions during recording");
    [view showResult:text provisional:YES];
    preview(view, directory, [appearance stringByAppendingString:@"-recording.png"]);
    view.cancelButton.hidden = YES;
    [view updateRecording:NO];
    NSScrollView *scroll = (NSScrollView *)view.subviews.lastObject;
    require([scroll isKindOfClass:NSScrollView.class] && !copyButton.enabled && !pasteButton.enabled,
            @"preview");
    NSTextView *body = scroll.documentView;
    require([body.string isEqual:text] && !body.editable && body.selectable,
            @"text readback");
    [view showResult:text provisional:NO];
    require(pasteButton.enabled && !pasteButton.hidden && copyButton.enabled && scroll == view.subviews.lastObject, @"reuse");

    [view showStatus:@"已輸入並存入歷史"];
    settings.micNote.stringValue = @"使用系統預設麥克風";

    preview(view, directory,
            [appearance stringByAppendingString:@"-result.png"]);
    [view showResult:@"" provisional:NO];
    require(!scroll.superview && !copyButton.enabled && !pasteButton.enabled, @"discard stale result");
    [window setContentSize:settings.bounds.size];
    window.contentView = settings;
    NSTabView *tabs = (NSTabView *)settings.subviews.firstObject;
    require(tabs.numberOfTabViewItems == 5, @"settings navigation");
    for (NSTabViewItem *tab in tabs.tabViewItems) {
      NSButton *row = nil;
      for (NSView *v in settings.subviews)
        if ([v isKindOfClass:NSButton.class] && [[(NSButton *)v title] isEqual:tab.label]) row=(NSButton *)v;
      require(row != nil, @"missing navigation item");
      [row performClick:nil];
      require(tabs.selectedTabViewItem == tab, @"navigation mismatch");
      [settings layoutSubtreeIfNeeded];
      for (NSView *v in tab.view.subviews) {
        require(NSContainsRect(tab.view.bounds,v.frame), @"settings clipped");
        if ([v isKindOfClass:NSControl.class] && ![v isKindOfClass:NSTextField.class])
          require([(NSControl *)v action] && [(NSControl *)v target] == NSApp, @"settings action");
      }
      preview(settings, directory, [NSString stringWithFormat:@"%@-%@.png",appearance,tab.label]);
    }
    [window close];
  }
}

int main(int argc, char **argv) {
  @autoreleasepool {
    [NSApplication sharedApplication];
    [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
    for (NSString *mode in @[
           NSAppearanceNameAqua, NSAppearanceNameDarkAqua,
           NSAppearanceNameAccessibilityHighContrastAqua,
           NSAppearanceNameAccessibilityHighContrastDarkAqua
         ])
      exercise(mode, argc == 2 ? @(argv[1]) : nil);
    puts("PASS: four appearances, target/action wiring, lazy result, preview, "
         "copy, clear");
  }
}
