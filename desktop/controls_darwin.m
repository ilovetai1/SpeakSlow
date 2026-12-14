#import "controls_darwin.h"

// Keep the two content surfaces opaque. System chrome and the temporary
// recording indicator own the material; text never sits on a live backdrop.
static const NSRect resultCard = {{16, 76}, {452, 160}};
static const NSRect inputCard = {{16, 248}, {452, 138}};
static const NSRect transcript = {{30, 119}, {424, 72}};

static NSTextField *label(NSView *view, NSString *title, NSRect frame,
                          CGFloat size, NSFontWeight weight, NSColor *color) {
  NSTextField *field = [NSTextField labelWithString:title];
  field.frame = frame;
  field.font = [NSFont systemFontOfSize:size weight:weight];
  field.textColor = color;
  field.lineBreakMode = NSLineBreakByTruncatingTail;
  [view addSubview:field];
  return field;
}

static NSButton *button(NSView *view, id target, SEL action, NSString *title,
                        NSRect frame) {
  NSButton *b = [NSButton buttonWithTitle:title target:target action:action];
  b.frame = frame;
  [view addSubview:b];
  return b;
}

static NSPopUpButton *picker(NSView *view, id target, SEL action,
                             NSString *name, CGFloat y) {
  NSPopUpButton *popup =
      [[NSPopUpButton alloc] initWithFrame:NSMakeRect(193, y, 266, 32)
                                 pullsDown:NO];
  popup.target = target;
  popup.action = action;
  [popup setAccessibilityLabel:name];
  [view addSubview:popup];
  return popup;
}

// Keep the static mark in a tiny view, not a window-sized backing store.
@interface SSWaveMark : NSView
@end

@implementation SSWaveMark
- (void)drawRect:(NSRect)dirty {
  [NSColor.controlAccentColor setFill];
  [[NSBezierPath bezierPathWithOvalInRect:self.bounds] fill];
  [NSColor.alternateSelectedControlTextColor setFill];
  const CGFloat heights[] = {8, 17, 26, 15, 8};
  for (int i = 0; i < 5; i++) {
    NSRect bar = NSMakeRect(9.5 + i * 5, 21 - heights[i] / 2, 3, heights[i]);
    [[NSBezierPath bezierPathWithRoundedRect:bar xRadius:1.5 yRadius:1.5] fill];
  }
}
@end

@implementation SSControlsView {
  NSTextField *_statusLabel;
  NSTextField *_resultLabel;
  NSTextField *_placeholder;
  NSButton *_copy;
  NSButton *_microphone;
  NSButton *_accessibility;
  NSTextView *_body;
}

- (BOOL)isFlipped {
  return YES;
}

// Use AppKit boxes rather than painting the whole panel into a Retina bitmap.
- (void)addSurface:(NSRect)rect {
  NSBox *surface = [[NSBox alloc] initWithFrame:rect];
  surface.boxType = NSBoxCustom;
  surface.titlePosition = NSNoTitle;
  surface.cornerRadius = 16;
  surface.fillColor = NSColor.controlBackgroundColor;
  surface.borderColor = NSColor.separatorColor;
  surface.borderWidth = 1;
  [surface setAccessibilityElement:NO];
  [self addSubview:surface];
}
- (void)addRule:(CGFloat)y {
  NSBox *line = [[NSBox alloc] initWithFrame:NSMakeRect(32, y, 420, 1)];
  line.boxType = NSBoxSeparator;
  [self addSubview:line];
}

- (instancetype)initWithTarget:(id)target {
  if (!(self = [super initWithFrame:NSMakeRect(0, 0, 484, 488)]))
    return nil;
  NSColor *ink = NSColor.labelColor, *muted = NSColor.secondaryLabelColor;
  [self addSurface:resultCard];
  [self addSurface:inputCard];
  [self addRule:194];
  [self addRule:337];
  [self
      addSubview:[[SSWaveMark alloc] initWithFrame:NSMakeRect(20, 15, 42, 42)]];
  _statusLabel = label(self, @"", NSMakeRect(74, 11, 264, 26), 19,
                       NSFontWeightSemibold, ink);
  _shortcutHint = [NSTextField wrappingLabelWithString:@""];
  _shortcutHint.font = [NSFont systemFontOfSize:12];
  _shortcutHint.textColor = muted;
  _shortcutHint.frame = NSMakeRect(74, 39, 394, 36);
  [self addSubview:_shortcutHint];
  _cancelButton = button(self, target, @selector(cancel:), @"取消目前工作",
                         NSMakeRect(339, 8, 132, 32));
  _fileResultsButton = button(self, target, @selector(showFileResults:),
                              @"音檔處理結果", _cancelButton.frame);
  _cancelButton.hidden = _fileResultsButton.hidden = YES;

  _resultLabel = label(self, @"本次辨識結果", NSMakeRect(31, 90, 276, 21), 14,
                       NSFontWeightSemibold, ink);
  _resultLabel.toolTip = @"預覽文字與更新時間依 Apple 語音模式而異。";
  _copy = button(self, target, @selector(copyResult:), @"複製結果",
                 NSMakeRect(347, 84, 106, 32));
  _copy.enabled = NO;
  _placeholder =
      label(self, @"錄音後，辨識文字會顯示在這裡。",
            NSMakeRect(31, 123, 421, 24), 15, NSFontWeightRegular, muted);
  [_placeholder setAccessibilityLabel:@"本次辨識文字"];

  button(self, target, @selector(read:), @"朗讀最新一筆",
         NSMakeRect(30, 199, 119, 32));
  _stopReadingButton = button(self, target, @selector(stopReading:),
                              @"停止朗讀", NSMakeRect(156, 199, 96, 32));
  _readingStatus = label(self, @"", NSMakeRect(270, 206, 181, 20), 12,
                         NSFontWeightRegular, muted);
  _readingStatus.alignment = NSTextAlignmentRight;
  [_readingStatus setAccessibilityLabel:@"朗讀狀態"];

  _shortcutSwitch =
      [NSButton checkboxWithTitle:@"啟用錄音快捷鍵"
                           target:target
                           action:@selector(toggleShortcutEnabled:)];
  _shortcutSwitch.frame = NSMakeRect(30, 258, 160, 25);
  [self addSubview:_shortcutSwitch];
  _shortcutPicker =
      picker(self, target, @selector(pickTrigger:), @"錄音觸發鍵", 255);
  label(self, @"輸入裝置", NSMakeRect(31, 295, 153, 20), 13,
        NSFontWeightRegular, ink);
  _micPicker =
      picker(self, target, @selector(pickedMicrophone:), @"輸入裝置", 287);
  _micPicker.menu.autoenablesItems = NO;
  _micNote = label(self, @"", NSMakeRect(31, 317, 424, 18), 11,
                   NSFontWeightRegular, muted);
  _pasteSwitch = [NSButton checkboxWithTitle:@"輸入到目標欄位"
                                      target:target
                                      action:@selector(outputChanged:)];
  _enterSwitch = [NSButton checkboxWithTitle:@"輸入後按 Enter 送出"
                                      target:target
                                      action:@selector(outputChanged:)];
  _pasteSwitch.frame = NSMakeRect(30, 349, 134, 25);
  _enterSwitch.frame = NSMakeRect(166, 349, 158, 25);
  [self addSubview:_pasteSwitch];
  [self addSubview:_enterSwitch];
  _resultCopySettings = button(self, target, @selector(configureCopy:),
                               @"複製快捷鍵…", NSMakeRect(320, 345, 139, 32));

  _microphone = button(self, target, @selector(microphonePermission:), @"",
                       NSMakeRect(13, 395, 157, 32));
  _microphone.bordered = NO;
  _microphone.contentTintColor = NSColor.controlAccentColor;
  _microphone.toolTip = @"設定麥克風權限…";
  _accessibility = button(self, target, @selector(accessibilityPermission:),
                          @"", NSMakeRect(171, 395, 166, 32));
  _accessibility.bordered = NO;
  _accessibility.contentTintColor = NSColor.controlAccentColor;
  _accessibility.toolTip = @"設定輔助使用…";
  button(self, target, @selector(refresh:), @"重新檢查權限",
         NSMakeRect(347, 395, 116, 32));
  button(self, target, @selector(history:), @"查看歷史",
         NSMakeRect(16, 440, 84, 32));
  button(self, target, @selector(showWriting:), @"寫作設定",
         NSMakeRect(106, 440, 84, 32));
  button(self, target, @selector(showImporter:), @"資料匯入",
         NSMakeRect(196, 440, 84, 32));
  button(self, target, @selector(openAudio:), @"轉錄音檔…",
         NSMakeRect(286, 440, 92, 32));
  button(self, target, @selector(showSubtitles:), @"字幕匯出",
         NSMakeRect(384, 440, 84, 32));
  return self;
}

- (void)showStatus:(NSString *)status {
  // Long notices must not overlap the right-hand file or cancel action.
  CGFloat width = _cancelButton.hidden && _fileResultsButton.hidden ? 394 : 260;
  [_statusLabel setFrameSize:NSMakeSize(width, 26)];
  _statusLabel.font = [NSFont systemFontOfSize:status.length > 13 ? 13 : 19
                                        weight:NSFontWeightSemibold];
  _statusLabel.stringValue = status;
  _statusLabel.toolTip = status;
}

- (void)showMicrophoneAccess:(NSString *)microphone
               accessibility:(BOOL)trusted {
  _microphone.title = [NSString stringWithFormat:@"麥克風 · %@…", microphone];
  _accessibility.title =
      trusted ? @"輔助使用 · 已允許…" : @"輔助使用 · 未允許…";
}

// A new session has no result. Avoid loading the text system until needed;
// release the scroll view and its backing storage when the result is cleared.
- (void)showResult:(NSString *)text provisional:(BOOL)provisional {
  _resultLabel.stringValue =
      provisional ? @"辨識預覽（可能修訂）" : @"本次辨識結果";
  _copy.enabled = !provisional && text.length > 0;
  _placeholder.hidden = text.length > 0;
  if (!text.length) {
    [_body.enclosingScrollView removeFromSuperview];
    _body = nil;
    return;
  }
  if (!_body) {
    NSScrollView *scroll = [NSTextView scrollableTextView];
    scroll.frame = transcript;
    scroll.borderType = NSNoBorder;
    scroll.drawsBackground = NO;
    _body = (NSTextView *)scroll.documentView;
    _body.editable = NO;
    _body.richText = NO;
    _body.selectable = YES;
    _body.drawsBackground = NO;
    _body.font = [NSFont systemFontOfSize:15];
    _body.textColor = NSColor.textColor;
    _body.textContainerInset = NSMakeSize(0, 2);
    [_body setAccessibilityLabel:@"本次辨識文字"];
    [self addSubview:scroll];
  }
  if (![_body.string isEqualToString:text]) {
    BOOL atEnd = NSMaxY(_body.visibleRect) >= NSMaxY(_body.bounds) - 2;
    _body.string = text;
    if (provisional && atEnd)
      [_body scrollRangeToVisible:NSMakeRange(text.length, 0)];
  }
}
@end
