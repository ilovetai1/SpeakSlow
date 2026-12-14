#import "controls_darwin.h"

// Keep the result surface opaque. System chrome and the temporary
// recording indicator own the material; text never sits on a live backdrop.
static const NSRect resultCard = {{16, 76}, {452, 164}};
static const NSRect transcript = {{30, 119}, {424, 108}};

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
- (instancetype)initWithTarget:(id)target {
  if (!(self = [super initWithFrame:NSMakeRect(0, 0, 484, 296)]))
    return nil;
  NSColor *ink = NSColor.labelColor, *muted = NSColor.secondaryLabelColor;
  [self addSurface:resultCard];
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

  button(self, target, @selector(history:), @"查看歷史", NSMakeRect(16, 250, 100, 32));
  button(self, target, @selector(openAudio:), @"轉錄音檔…", NSMakeRect(121, 250, 110, 32));
  button(self, target, @selector(showSettings:), @"設定…", NSMakeRect(374, 250, 94, 32));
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

@interface SSSettingsPage : NSView
@end
@implementation SSSettingsPage
- (BOOL)isFlipped { return YES; }
@end

static NSView *page(NSTabView *tabs, NSString *title) {
  NSTabViewItem *tab = [[NSTabViewItem alloc] initWithIdentifier:title];
  tab.label = title;
  tab.view = [[SSSettingsPage alloc] initWithFrame:NSMakeRect(0, 0, 484, 310)];
  [tabs addTabViewItem:tab];
  return tab.view;
}

@implementation SSSettingsView {
  NSButton *_microphone, *_accessibility;
}
- (instancetype)initWithTarget:(id)target {
  if (!(self = [super initWithFrame:NSMakeRect(0, 0, 534, 392)])) return nil;
  NSTabView *tabs = [[NSTabView alloc] initWithFrame:NSMakeRect(10, 35, 514, 347)];
  [self addSubview:tabs];
  _notice = label(self, @"", NSMakeRect(22, 9, 490, 20), 12, NSFontWeightRegular, NSColor.secondaryLabelColor);
  NSColor *ink = NSColor.labelColor, *muted = NSColor.secondaryLabelColor;
  NSView *input = page(tabs, @"輸入");
  _shortcutSwitch =
      [NSButton checkboxWithTitle:@"啟用錄音快捷鍵"
                           target:target
                           action:@selector(toggleShortcutEnabled:)];
  _shortcutSwitch.frame = NSMakeRect(30, 26, 160, 25);
  [input addSubview:_shortcutSwitch];
  _shortcutPicker =
      picker(input, target, @selector(pickTrigger:), @"錄音觸發鍵", 23);
  label(input, @"輸入裝置", NSMakeRect(31, 63, 153, 20), 13,
        NSFontWeightRegular, ink);
  _micPicker =
      picker(input, target, @selector(pickedMicrophone:), @"輸入裝置", 55);
  _micPicker.menu.autoenablesItems = NO;
  _micNote = label(input, @"", NSMakeRect(31, 85, 424, 18), 11,
                   NSFontWeightRegular, muted);
  _pasteSwitch = [NSButton checkboxWithTitle:@"輸入到目標欄位"
                                      target:target
                                      action:@selector(outputChanged:)];
  _enterSwitch = [NSButton checkboxWithTitle:@"輸入後按 Enter 送出"
                                      target:target
                                      action:@selector(outputChanged:)];
  _pasteSwitch.frame = NSMakeRect(30, 117, 134, 25);
  _enterSwitch.frame = NSMakeRect(166, 117, 158, 25);
  [input addSubview:_pasteSwitch];
  [input addSubview:_enterSwitch];
  _resultCopySettings = button(input, target, @selector(configureCopy:),
                               @"複製快捷鍵…", NSMakeRect(320, 113, 139, 32));


  label(input, @"Apple 語音模式", NSMakeRect(31, 168, 150, 22), 13, NSFontWeightRegular, ink);
  _mode = picker(input, target, @selector(selectMode:), @"Apple 語音模式", 162);
  for (NSArray *row in @[@[@"準確", @"accurate"], @[@"快速回應", @"responsive"], @[@"聽寫", @"dictation"]]) {
    [_mode addItemWithTitle:row[0]];
    _mode.lastItem.representedObject = row[1];
  }
  button(input, target, @selector(probeAssets:), @"檢查中文語音資產", NSMakeRect(25, 214, 200, 32));
  button(input, target, @selector(installAssets:), @"下載中文語音資產", NSMakeRect(242, 214, 210, 32));
  NSMutableDictionary *items = [NSMutableDictionary dictionary];
  void (^toggle)(NSView *, NSString *, NSString *, CGFloat) =
      ^(NSView *parent, NSString *name, NSString *key, CGFloat y) {
    NSButton *b = [NSButton checkboxWithTitle:name target:target action:@selector(changeSetting:)];
    b.identifier = key;
    b.frame = NSMakeRect(30, y, 430, 25);
    [parent addSubview:b];
    items[key] = b;
  };
  NSView *writing = page(tabs, @"文字與 AI");
  toggle(writing, @"辨識文字轉為台灣繁體", @"convert_transcription", 20);
  toggle(writing, @"依停頓自動分行", @"auto_line_break", 52);
  toggle(writing, @"自動列點（第一、第二…）", @"auto_format_lists", 84);
  toggle(writing, @"自動潤稿", @"enable_ai_optimization", 116);
  button(writing, target, @selector(showWriting:), @"寫作設定", NSMakeRect(24, 158, 206, 32));
  button(writing, target, @selector(provider:), @"設定潤稿服務…", NSMakeRect(244, 158, 206, 32));
  button(writing, target, @selector(dictionary:), @"編輯替換字典…", NSMakeRect(24, 201, 206, 32));
  button(writing, target, @selector(emojiAliases:), @"自訂語音符號…", NSMakeRect(244, 201, 206, 32));
  label(writing, @"寫作設定也可管理各 App 的格式、改詞建議與字典檔案。", NSMakeRect(30, 251, 444, 20), 12, NSFontWeightRegular, muted);
  NSView *history = page(tabs, @"歷史與資料");
  toggle(history, @"保存錄音", @"save_audio", 23);
  label(history, @"在歷史紀錄中可設定錄音保留期限、播放原音及重新辨識。", NSMakeRect(31, 57, 440, 20), 12, NSFontWeightRegular, muted);
  button(history, target, @selector(history:), @"歷史紀錄與保留期限", NSMakeRect(25, 96, 210, 32));
  button(history, target, @selector(retry:), @"重新辨識中斷錄音", NSMakeRect(244, 96, 210, 32));
  button(history, target, @selector(showImporter:), @"資料匯入", NSMakeRect(25, 144, 210, 32));
  button(history, target, @selector(showSubtitles:), @"字幕匯出", NSMakeRect(244, 144, 210, 32));
  NSView *general = page(tabs, @"視窗");
  toggle(general, @"啟動時顯示語音輸入視窗", @"show_controls_on_launch", 22);
  toggle(general, @"語音輸入視窗置頂", @"window_always_on_top", 59);
  toggle(general, @"最小化時收至選單列", @"minimize_to_tray", 96);
  toggle(general, @"關閉主視窗後繼續在背景執行", @"close_to_tray", 133);
  label(general, @"視窗透明度", NSMakeRect(31, 190, 110, 22), 13, NSFontWeightRegular, ink);
  _opacity = [NSSlider sliderWithValue:100 minValue:30 maxValue:100 target:target action:@selector(changeOpacity:)];
  _opacity.frame = NSMakeRect(148, 188, 238, 26);
  _opacity.continuous = NO;
  [_opacity setAccessibilityLabel:@"視窗透明度"];
  [general addSubview:_opacity];
  _opacityLabel = label(general, @"100%", NSMakeRect(402, 190, 58, 22), 13, NSFontWeightRegular, ink);
  label(general, @"從選單列的「聲慢³」可隨時開啟控制面板和設定。", NSMakeRect(30, 244, 440, 20), 12, NSFontWeightRegular, muted);
  _switches = items;
  NSView *access = page(tabs, @"權限與關於");
  label(access, @"系統權限", NSMakeRect(26, 21, 430, 20), 14, NSFontWeightSemibold, ink);
  _microphone = button(access, target, @selector(microphonePermission:), @"",
                       NSMakeRect(13, 53, 157, 32));
  _microphone.bordered = NO;
  _microphone.contentTintColor = NSColor.controlAccentColor;
  _microphone.toolTip = @"設定麥克風權限…";
  _accessibility = button(access, target, @selector(accessibilityPermission:),
                          @"", NSMakeRect(171, 53, 166, 32));
  _accessibility.bordered = NO;
  _accessibility.contentTintColor = NSColor.controlAccentColor;
  _accessibility.toolTip = @"設定輔助使用…";
  button(access, target, @selector(refresh:), @"重新檢查權限",
         NSMakeRect(347, 53, 116, 32));

  label(access, @"麥克風用於錄音。輔助使用用於快捷鍵和自動輸入。", NSMakeRect(26, 99, 438, 21), 12, NSFontWeightRegular, muted);
  NSString *version = [NSBundle.mainBundle objectForInfoDictionaryKey:@"CFBundleShortVersionString"];
  label(access, [@"SpeakSlow " stringByAppendingString:version ?: @""], NSMakeRect(26, 165, 430, 24), 16, NSFontWeightSemibold, ink);
  label(access, @"Apple Speech · 台灣中文", NSMakeRect(26, 197, 430, 20), 13, NSFontWeightRegular, muted);
  return self;
}
- (void)showMicrophoneAccess:(NSString *)microphone
               accessibility:(BOOL)trusted {
  _microphone.title = [NSString stringWithFormat:@"麥克風 · %@…", microphone];
  _accessibility.title =
      trusted ? @"輔助使用 · 已允許…" : @"輔助使用 · 未允許…";
}

@end
