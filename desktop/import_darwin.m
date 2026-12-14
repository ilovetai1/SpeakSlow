#import "import_darwin.h"
#import "_cgo_export.h"

static char childExit;
@implementation SSImportWindow {
  NSMutableArray<NSTextField *> *_paths;
  NSMutableArray<NSButton *> *_pickers;
  NSButton *_start, *_cancel, *_open, *_existing, *_allowMissing;
  NSTextField *_status;
  NSString *_snapshotAllowingMissing;
  BOOL _busy, _opening;
  NSRunningApplication *_child;
}
- (instancetype)init {
  NSWindow *w = [[NSWindow alloc]
      initWithContentRect:NSMakeRect(0, 0, 690, 340)
                styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
                  backing:NSBackingStoreBuffered
                    defer:NO];
  self = [super initWithWindow:w];
  if (!self)
    return nil;
  w.title = @"SpeakSlow 3 · 資料匯入";
  w.releasedWhenClosed = NO;
  w.delegate = self;
  char *path = goProfilePath();
  NSString *active = [NSString stringWithUTF8String:path];
  free(path);
  NSTextField *info = [NSTextField
      wrappingLabelWithString:
          @"選擇舊版 SQLite 快照與需要的錄音複本，匯入至全新候選資料夾。"];
  info.frame = NSMakeRect(16, 295, 660, 30);
  [w.contentView addSubview:info];
  _paths = [NSMutableArray new];
  _pickers = [NSMutableArray new];
  NSArray *labels =
      @[ @"歷史快照", @"音檔複本", @"中斷錄音複本", @"目的資料夾" ];
  NSArray *hints = @[
    @"獨立 .snapshot 檔", @"有歷史音檔時選擇", @"需要救援時選擇",
    @"輸入新資料夾的完整路徑"
  ];
  for (NSInteger i = 0; i < 4; i++) {
    CGFloat y = 254 - i * 39;
    NSTextField *label = [NSTextField labelWithString:labels[i]];
    label.frame = NSMakeRect(16, y, 120, 25);
    [w.contentView addSubview:label];
    NSTextField *field = [NSTextField textFieldWithString:@""];
    field.frame = NSMakeRect(145, y, 435, 26);
    field.placeholderString = hints[i];
    if (i == 0)
      field.delegate = self;
    [field setAccessibilityLabel:labels[i]];
    [w.contentView addSubview:field];
    [_paths addObject:field];
    NSButton *pick = [NSButton buttonWithTitle:i == 3 ? @"選擇上層…" : @"選擇…"
                                        target:self
                                        action:@selector(pick:)];
    pick.tag = i;
    pick.frame = NSMakeRect(583, y - 2, 92, 30);
    [w.contentView addSubview:pick];
    [_pickers addObject:pick];
  }
  _paths[3].stringValue = [active.stringByDeletingLastPathComponent
      stringByAppendingPathComponent:
          [NSString
              stringWithFormat:@"SpeakSlow-匯入-%@",
                               [NSUUID.UUID.UUIDString substringToIndex:8]]];
  _allowMissing = [NSButton checkboxWithTitle:@"缺少音檔複本時，仍匯入該筆文字"
                                       target:self
                                       action:@selector(chooseMissing:)];
  _allowMissing.toolTip = @"未提供音檔資料夾時，所有音檔參照都會從新複本移除。";
  _allowMissing.frame = NSMakeRect(16, 111, 650, 26);
  [w.contentView addSubview:_allowMissing];
  _status = [NSTextField wrappingLabelWithString:@""];
  _status.frame = NSMakeRect(16, 57, 658, 49);
  [_status setAccessibilityLabel:@"資料匯入狀態"];
  [w.contentView addSubview:_status];
  _start = [self button:@"匯入複本" x:12 width:105 selector:@selector(start:)];
  _cancel = [self button:@"取消匯入"
                       x:122
                   width:105
                selector:@selector(cancel:)];
  _open = [self button:@"開啟目的資料夾的候選"
                     x:231
                 width:208
              selector:@selector(open:)];
  _existing = [self button:@"開啟既有候選資料…"
                         x:444
                     width:223
                  selector:@selector(existing:)];
  [self busy:NO];
  [w center];
  return self;
}
- (NSButton *)button:(NSString *)title
                   x:(CGFloat)x
               width:(CGFloat)width
            selector:(SEL)sel {
  NSButton *b = [NSButton buttonWithTitle:title target:self action:sel];
  b.frame = NSMakeRect(x, 20, width, 36);
  [self.window.contentView addSubview:b];
  return b;
}
- (void)busy:(BOOL)busy {
  _busy = busy;
  for (NSTextField *p in _paths)
    p.enabled = !busy;
  for (NSButton *b in _pickers)
    b.enabled = !busy;
  _start.enabled = _allowMissing.enabled = !busy;
  _existing.enabled = _open.enabled = !busy && !_opening && !_child;
  _cancel.enabled = busy;
}
- (void)showSnapshot:(NSString *)snapshot {
  if (snapshot && !_busy) {
    if (![_paths[0].stringValue isEqualToString:snapshot])
      _allowMissing.state = NSControlStateValueOff;
    _paths[0].stringValue = snapshot;
  }
  [self.window makeKeyAndOrderFront:nil];
}
- (void)chooseMissing:(NSButton *)sender {
  _snapshotAllowingMissing = sender.state == NSControlStateValueOn
                                 ? [_paths[0].stringValue copy]
                                 : nil;
}
- (void)controlTextDidChange:(NSNotification *)note {
  _allowMissing.state = NSControlStateValueOff;
}
- (void)pick:(NSButton *)sender {
  NSInteger i = sender.tag;
  NSOpenPanel *p = [NSOpenPanel openPanel];
  p.canChooseFiles = i == 0;
  p.canChooseDirectories = i != 0;
  [p beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse r) {
              if (r != NSModalResponseOK)
                return;
              NSString *path = p.URL.path;
              if (i == 3)
                path = [path
                    stringByAppendingPathComponent:
                        self->_paths[3].stringValue.lastPathComponent.length
                            ? self->_paths[3].stringValue.lastPathComponent
                            : @"SpeakSlow-匯入"];
              if (i == 0 && ![self->_paths[i].stringValue isEqualToString:path])
                self->_allowMissing.state = NSControlStateValueOff;
              self->_paths[i].stringValue = path;
            }];
}
- (void)start:(id)sender {
  if (_busy)
    return;
  for (NSInteger i = 0; i < 4; i++) {
    NSString *path = _paths[i].stringValue;
    if ((!path.length && (i == 0 || i == 3)) ||
        (path.length && !path.isAbsolutePath)) {
      _status.stringValue =
          @"請提供快照與目的資料夾的完整路徑，選填的路徑也須完整。";
      return;
    }
  }
  // Accessibility clients can replace a field without a text-change notification.
  BOOL allowMissing = _allowMissing.state == NSControlStateValueOn &&
                      [_snapshotAllowingMissing isEqualToString:_paths[0].stringValue];
  if (!goBeginImport((char *)_paths[0].stringValue.fileSystemRepresentation,
                     (char *)_paths[3].stringValue.fileSystemRepresentation,
                     (char *)_paths[1].stringValue.UTF8String,
                     (char *)_paths[2].stringValue.UTF8String,
                     allowMissing)) {
    _status.stringValue = @"目前無法啟動匯入";
    return;
  }
  _snapshotAllowingMissing = nil;
  _allowMissing.state = NSControlStateValueOff;
  [self busy:YES];
  _status.stringValue = @"正在檢查快照並複製資料";
}
- (void)cancel:(id)sender {
  if (_busy) {
    _cancel.enabled = NO;
    goCancelImport();
    _status.stringValue = @"正在取消匯入";
  }
}
- (void)windowWillClose:(NSNotification *)note {
  _allowMissing.state = NSControlStateValueOff;
  [self cancel:nil];
}
- (void)copiedFiles:(long long)count {
  if (_busy && _cancel.enabled)
    _status.stringValue =
        [NSString stringWithFormat:@"正在匯入，已複製 %lld 個音檔", count];
}
- (void)finished:(NSDictionary *)result {
  [self busy:NO];
  if (!result || result[@"issue"]) {
    _status.stringValue = result[@"issue"] ?: @"無法讀取匯入結果";
    return;
  }
  _status.stringValue =
      [NSString stringWithFormat:@"匯入完成：%@ 筆歷史、%@ 個詞條、%@ "
                                 @"項設定、%@ 個音檔；其中 %@ 筆為中斷救援。",
                                 result[@"history"], result[@"words"],
                                 result[@"settings"], result[@"audioFiles"],
                                 result[@"rescued"]];
  if ([result[@"missingRows"] longLongValue] > 0)
    _status.stringValue = [_status.stringValue
        stringByAppendingFormat:@" %@ 筆缺少音檔，已保留文字。",
                                result[@"missingRows"]];
  if ([result[@"reclaimed"] boolValue])
    _status.stringValue = [_status.stringValue
        stringByAppendingString:@" 已重新處理前次中斷匯入。"];
  if ([result[@"cleanupWarning"] boolValue])
    _status.stringValue = [_status.stringValue
        stringByAppendingString:@" 已發布資料，但暫存目錄未能清理。"];
}
- (void)existing:(id)sender {
  NSOpenPanel *p = [NSOpenPanel openPanel];
  p.canChooseDirectories = YES;
  p.canChooseFiles = NO;
  [p beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse r) {
              if (r == NSModalResponseOK)
                [self openProfile:p.URL.path];
            }];
}
- (void)open:(id)sender {
  [self openProfile:_paths[3].stringValue];
}
- (void)openProfile:(NSString *)path {
  char *issue = goCheckOpenProfile((char *)path.fileSystemRepresentation);
  if (issue) {
    _status.stringValue = [NSString stringWithUTF8String:issue];
    free(issue);
    return;
  }
  NSString *handoff = SSYieldProfileShortcuts();
  if (handoff) {
    _status.stringValue = handoff;
    return;
  }
  _opening = YES;
  NSWorkspaceOpenConfiguration *config =
      [NSWorkspaceOpenConfiguration configuration];
  config.createsNewApplicationInstance = YES;
  config.arguments = @[ @"-profile", path ];
  _open.enabled = _existing.enabled = NO;
  [NSWorkspace.sharedWorkspace
      openApplicationAtURL:NSBundle.mainBundle.bundleURL
             configuration:config
         completionHandler:^(NSRunningApplication *app, NSError *err) {
           dispatch_async(dispatch_get_main_queue(), ^{
             self->_opening = NO;
             if (err || !app || app.terminated) {
               SSResumeProfileShortcuts();
               [self busy:self->_busy];
               self->_status.stringValue = @"無法開啟候選資料夾";
               return;
             }
             self->_child = app;
             [app addObserver:self
                   forKeyPath:@"terminated"
                      options:NSKeyValueObservingOptionInitial |
                              NSKeyValueObservingOptionNew
                      context:&childExit];
             [self busy:self->_busy];
             self->_status.stringValue =
                 @"已啟動獨立候選。結束該候選後，原資料與快捷鍵即可繼續使用。";
           });
         }];
}
- (void)observeValueForKeyPath:(NSString *)key
                      ofObject:(id)obj
                        change:(NSDictionary *)change
                       context:(void *)context {
  if (context != &childExit) {
    [super observeValueForKeyPath:key
                         ofObject:obj
                           change:change
                          context:context];
    return;
  }
  NSRunningApplication *app = obj;
  if (!app.terminated)
    return;
  dispatch_async(dispatch_get_main_queue(), ^{
    if (self->_child != app)
      return;
    [app removeObserver:self forKeyPath:@"terminated" context:&childExit];
    self->_child = nil;
    SSResumeProfileShortcuts();
    [self busy:self->_busy];
    if (!self->_busy)
      self->_status.stringValue = @"已回到原資料並重新檢查快捷鍵";
  });
}
- (void)dealloc {
  if (_child)
    [_child removeObserver:self forKeyPath:@"terminated" context:&childExit];
}
@end
