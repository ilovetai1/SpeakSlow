#import "controls_darwin.h"
#import <CoreText/CoreText.h>

NSMenu *SSStatusMenu(id target) {
  NSMenu *menu = [NSMenu new];
  [menu addItemWithTitle:@"控制面板" action:@selector(showControls:) keyEquivalent:@""].target = target;
  [menu addItemWithTitle:@"設定…" action:@selector(showSettings:) keyEquivalent:@","].target = target;
  [menu addItemWithTitle:@"結束" action:@selector(quit:) keyEquivalent:@""].target = target;
  return menu;
}

// The v2 panel is 472 x 470 including a 32 pt transparent gutter.
// AppKit supplies the shadow outside the 408 x 406 content bounds.
static NSColor *rgb(unsigned n) {
  return [NSColor colorWithSRGBRed:(n >> 16)/255.0 green:((n >> 8)&255)/255.0
                             blue:(n&255)/255.0 alpha:1];
}
static NSColor *tone(unsigned light, unsigned dark) {
  return [NSColor colorWithName:nil dynamicProvider:^NSColor *(NSAppearance *a) {
    return rgb([[a bestMatchFromAppearancesWithNames:@[NSAppearanceNameAqua, NSAppearanceNameDarkAqua]]
                isEqual:NSAppearanceNameDarkAqua] ? dark : light);
  }];
}
static NSFont *panelFont(CGFloat size) {
  static dispatch_once_t once;
  dispatch_once(&once, ^{
    for (NSString *name in @[@"GenWanMin2TC-M.otf", @"jf-openhuninn-2.1.ttf"]) {
      NSURL *url = [NSBundle.mainBundle.resourceURL URLByAppendingPathComponent:name];
      if (!NSBundle.mainBundle.bundleIdentifier)
        url = [NSURL fileURLWithPath:[@"src/fonts" stringByAppendingPathComponent:name]];
      if (url && !CTFontManagerRegisterFontsForURL((__bridge CFURLRef)url,kCTFontManagerScopeProcess,NULL))
        NSLog(@"Unable to register bundled font %@", name);
    }
  });
  return [NSFont fontWithName:@"jf-openhuninn-2.1" size:size] ?: [NSFont systemFontOfSize:size];
}
static void gradient(NSBezierPath *shape, NSColor *start, NSColor *end) {
  [[[NSGradient alloc] initWithStartingColor:start endingColor:end] drawInBezierPath:shape angle:45];
}
static NSBezierPath *rounded(NSRect r, CGFloat radius) {
  return [NSBezierPath bezierPathWithRoundedRect:r xRadius:radius yRadius:radius];
}
static NSTextField *label(NSView *view, NSString *title, NSRect frame,
                          CGFloat size, NSFontWeight weight, NSColor *color) {
  NSTextField *field = [NSTextField labelWithString:title];
  field.frame = frame;
  field.font = weight == NSFontWeightRegular ? panelFont(size) : [NSFont systemFontOfSize:size weight:weight];
  field.textColor = color;
  field.lineBreakMode = NSLineBreakByTruncatingTail;
  [view addSubview:field];
  return field;
}
static NSButton *button(NSView *view, id target, SEL action, NSString *title, NSRect frame) {
  NSButton *b = [NSButton buttonWithTitle:title target:target action:action];
  b.frame = frame;
  b.font = panelFont(13);
  [view addSubview:b];
  return b;
}
static NSPopUpButton *picker(NSView *view, id target, SEL action, NSString *name, CGFloat y) {
  NSPopUpButton *popup = [[NSPopUpButton alloc] initWithFrame:NSMakeRect(205, y, 284, 32) pullsDown:NO];
  popup.target = target;
  popup.action = action;
  popup.font = panelFont(13);
  [popup setAccessibilityLabel:name];
  [view addSubview:popup];
  return popup;
}

static NSImage *symbol(NSString *name, CGFloat size) {
  NSImage *image = [NSImage imageWithSystemSymbolName:name accessibilityDescription:nil];
  return [image imageWithSymbolConfiguration:[NSImageSymbolConfiguration configurationWithPointSize:size weight:NSFontWeightMedium]];
}
static NSButton *tool(NSView *view, id target, SEL action, NSString *title, NSString *icon, CGFloat x, CGFloat y) {
  NSButton *b = button(view,target,action,title,NSMakeRect(x,y,29,29));
  b.bordered = NO;
  b.image = symbol(icon,15);
  b.imagePosition = NSImageOnly;
  b.contentTintColor = tone(0x4b5563,0xd1d5db);
  b.toolTip = title;
  [b setAccessibilityLabel:title];
  return b;
}

@interface SSWaveButton : NSButton
@property BOOL recording;
@end
@implementation SSWaveButton
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }
- (void)drawRect:(NSRect)dirty {
  NSBezierPath *circle = [NSBezierPath bezierPathWithOvalInRect:NSInsetRect(self.bounds,5,5)];
  [NSGraphicsContext saveGraphicsState];
  NSShadow *shadow = [NSShadow new];
  shadow.shadowBlurRadius = 5;
  shadow.shadowOffset = NSMakeSize(0,-2);
  shadow.shadowColor = [NSColor.blackColor colorWithAlphaComponent:.16];
  [shadow set];
  [tone(0xe2e8f0,0x374151) setFill];
  [circle fill];
  [NSGraphicsContext restoreGraphicsState];
  gradient(circle,tone(0xf1f5f9,0x374151),tone(0xe2e8f0,0x4b5563));
  [[NSColor.whiteColor colorWithAlphaComponent:.8] setStroke];
  circle.lineWidth = 2;
  [circle stroke];
  if (self.highlighted) {
    [[NSColor.blackColor colorWithAlphaComponent:.08] setFill];
    [circle fill];
  }
  [tone(0x475569,0xd1d5db) setFill];
  CGFloat levels[] = {11,23,17,10};
  for (int i=0;i<4;i++) {
    CGFloat h = self.recording ? levels[i] : 8;
    [rounded(NSMakeRect(25+i*7,37-h/2,3,h),1.5) fill];
  }
}
@end

@implementation SSControlsView {
  NSTextField *_statusLabel, *_placeholder, *_uses, *_characters;
  NSButton *_copy, *_paste;
  NSTextView *_body;
  SSWaveButton *_wave;
}
- (BOOL)isFlipped {return YES;}
- (BOOL)mouseDownCanMoveWindow {return YES;}
- (void)drawRect:(NSRect)dirty {
  gradient(rounded(self.bounds,24),tone(0xf8fafc,0x111827),tone(0xf3f4f6,0x1f2937));
  if (_body) {
    NSBezierPath *card = rounded(NSMakeRect(16,194,376,171),12);
    [tone(0xffffff,0x1f2937) setFill];
    [card fill];
    [tone(0xe5e7eb,0x374151) setStroke];
    [card stroke];
  }
}
- (instancetype)initWithTarget:(id)target {
  if (!(self = [super initWithFrame:NSMakeRect(0,0,408,406)])) return nil;
  NSImageView *icon = [[NSImageView alloc] initWithFrame:NSMakeRect(16,19,22,22)];
  icon.image = NSBundle.mainBundle.bundleIdentifier ? NSApp.applicationIconImage :
      [[NSImage alloc] initWithContentsOfFile:@"assets/icon.png"];
  [self addSubview:icon];
  NSTextField *title = label(self,@"聲聲慢",NSMakeRect(45,19,80,24),16,NSFontWeightRegular,tone(0x111827,0xf3f4f6));
  title.font = [NSFont fontWithName:@"GenWanMin2TC-M" size:17] ?: title.font;
  _paste = tool(self,target,@selector(pasteResult:),@"重新貼上本次結果",@"doc.on.clipboard",154,15);
  _paste.enabled = NO;
  _paste.hidden = YES;
  _copy = tool(self,target,@selector(copyResult:),@"複製結果",@"doc.on.doc",184,15);
  _copy.enabled = NO;
  _copy.hidden = YES;
  tool(self,target,@selector(history:),@"查看歷史",@"clock.arrow.circlepath",214,15);
  tool(self,target,@selector(openAudio:),@"轉錄音檔…",@"doc.text",244,15);
  tool(self,target,@selector(showSettings:),@"設定…",@"gearshape",274,15);
  _pinButton = tool(self,target,@selector(togglePin:),@"視窗置頂",@"pin",304,15);
  tool(self,target,@selector(minimizePanel:),@"縮小",@"minus",334,15);
  tool(self,target,@selector(closePanel:),@"關閉",@"xmark",364,15);
  _wave = [[SSWaveButton alloc] initWithFrame:NSMakeRect(167,59,74,74)];
  _wave.target = target;
  _wave.action = @selector(toggle:);
  _wave.bordered = NO;
  [_wave setAccessibilityLabel:@"開始／停止錄音"];
  _wave.toolTip = @"開始／停止錄音";
  [self addSubview:_wave];
  _cancelButton = tool(self,target,@selector(cancel:),@"取消目前工作",@"xmark.circle",257,82);
  _fileResultsButton = tool(self,target,@selector(showFileResults:),@"音檔處理結果",@"list.bullet.rectangle",257,82);
  _cancelButton.hidden = _fileResultsButton.hidden = YES;
  _shortcutHint = label(self,@"",NSMakeRect(12,143,384,24),15,NSFontWeightRegular,tone(0x374151,0xd1d5db));
  _shortcutHint.alignment = NSTextAlignmentCenter;
  _statusLabel = label(self,@"",NSMakeRect(10,168,388,22),12,NSFontWeightRegular,tone(0x4b5563,0x9ca3af));
  _statusLabel.alignment = NSTextAlignmentCenter;
  _placeholder = label(self,@"錄音中按 Esc 可以取消喔",NSMakeRect(20,268,368,24),14,NSFontWeightRegular,tone(0x8490a0,0x9ca3af));
  _placeholder.alignment = NSTextAlignmentCenter;
  [_placeholder setAccessibilityLabel:@"本次辨識文字"];
  _uses = label(self,@"",NSMakeRect(20,381,180,18),11,NSFontWeightRegular,tone(0x0284c7,0x38bdf8));
  _characters = label(self,@"",NSMakeRect(208,381,180,18),11,NSFontWeightRegular,_uses.textColor);
  _characters.alignment = NSTextAlignmentRight;
  return self;
}
- (void)showStats:(long long)uses characters:(long long)characters {
  _uses.stringValue = [NSString stringWithFormat:@"用了 %lld 次",uses];
  _characters.stringValue = [NSString stringWithFormat:@"%@ 字",[NSNumberFormatter localizedStringFromNumber:@(characters) numberStyle:NSNumberFormatterDecimalStyle]];
}
- (void)updateRecording:(BOOL)recording {
  _wave.recording = recording;
  _shortcutHint.hidden = !_cancelButton.hidden;
  _statusLabel.frame = NSMakeRect(10,_shortcutHint.hidden ? 143 : 168,388,24);
  _statusLabel.font = panelFont(_shortcutHint.hidden ? 15 : 12);
  _placeholder.stringValue = _wave.recording ? @"再次點擊聲波按鈕結束錄音" : @"錄音中按 Esc 可以取消喔";
  _wave.enabled = _cancelButton.hidden || _wave.recording;
  _wave.needsDisplay = YES;
}
- (void)showStatus:(NSString *)status {
  _statusLabel.stringValue = [status isEqual:@"就緒"] ? @"" : status;
  _statusLabel.toolTip = status;
}
- (void)showResult:(NSString *)text provisional:(BOOL)provisional {
  _paste.enabled = _copy.enabled = !provisional && text.length > 0;
  _paste.hidden = _copy.hidden = !_copy.enabled;
  _placeholder.hidden = text.length > 0;
  self.needsDisplay = YES;
  if (!text.length) {
    [_body.enclosingScrollView removeFromSuperview];
    _body = nil;
    return;
  }
  if (!_body) {
    NSScrollView *scroll = [NSTextView scrollableTextView];
    scroll.frame = NSMakeRect(28,206,352,147);
    scroll.borderType = NSNoBorder;
    scroll.drawsBackground = NO;
    _body = (NSTextView *)scroll.documentView;
    _body.editable = NO;
    _body.richText = NO;
    _body.selectable = YES;
    _body.drawsBackground = NO;
    _body.font = panelFont(14);
    _body.textContainerInset = NSMakeSize(0,2);
    NSMutableParagraphStyle *style = [NSMutableParagraphStyle new];
    style.lineSpacing = 6;
    _body.defaultParagraphStyle = style;
    [self addSubview:scroll];
  }
  _body.textColor = provisional ? tone(0x1e40af,0x93c5fd) : tone(0x1f2937,0xe5e7eb);
  [_body setAccessibilityLabel:provisional ? @"辨識預覽（可能修訂）" : @"本次辨識文字"];
  if (![_body.string isEqualToString:text]) {
    BOOL atEnd = NSMaxY(_body.visibleRect) >= NSMaxY(_body.bounds)-2;
    _body.string = text;
    if (provisional && atEnd) [_body scrollRangeToVisible:NSMakeRange(text.length,0)];
  }
}
@end

// Keep NSButton's checkbox semantics, key handling and accessibility value.
@interface SSPreferenceToggle : NSButton
@end
@implementation SSPreferenceToggle
- (void)drawRect:(NSRect)dirty {
  BOOL on = self.state == NSControlStateValueOn;
  NSColor *ink = self.enabled ? tone(0x1f2937,0xe5e7eb) : NSColor.disabledControlTextColor;
  NSDictionary *attributes = @{NSFontAttributeName:panelFont(14), NSForegroundColorAttributeName:ink};
  CGFloat mid = NSMidY(self.bounds);
  [self.title drawAtPoint:NSMakePoint(0, mid - [self.title sizeWithAttributes:attributes].height/2)
           withAttributes:attributes];
  CGFloat x = NSWidth(self.bounds)-36;
  NSColor *track = on ? rgb(0x2563eb) : tone(0xd1d5db,0x4b5563);
  [[track colorWithAlphaComponent:self.enabled ? (self.highlighted ? .75 : 1) : .45] setFill];
  [rounded(NSMakeRect(x,mid-10,36,20),10) fill];
  [NSColor.whiteColor setFill];
  [[NSBezierPath bezierPathWithOvalInRect:NSMakeRect(x+(on?18:2),mid-8,16,16)] fill];
}
@end

static NSButton *preference(NSView *parent, id target, SEL action, NSString *title, NSRect frame) {
  SSPreferenceToggle *toggle = [[SSPreferenceToggle alloc] initWithFrame:frame];
  [toggle setButtonType:NSButtonTypeSwitch];
  toggle.title = title;
  toggle.target = target;
  toggle.action = action;
  [toggle setAccessibilityLabel:title];
  [parent addSubview:toggle];
  return toggle;
}

@interface SSSettingsPage : NSView
@end
@implementation SSSettingsPage
- (BOOL)isFlipped { return YES; }
@end

static NSView *page(NSTabView *tabs, NSString *title) {
  NSTabViewItem *tab = [[NSTabViewItem alloc] initWithIdentifier:title];
  tab.label = title;
  tab.view = [[SSSettingsPage alloc] initWithFrame:tabs.contentRect];
  [tabs addTabViewItem:tab];
  return tab.view;
}

@implementation SSSettingsView {
  NSButton *_microphone, *_accessibility;
  NSTabView *_tabs;
  NSArray<NSButton *> *_navigation;
  NSTextField *_heading;
}
- (BOOL)isFlipped {return YES;}
- (BOOL)mouseDownCanMoveWindow {return YES;}
- (void)drawRect:(NSRect)dirty {
  [NSGraphicsContext saveGraphicsState];
  [rounded(self.bounds,16) addClip];
  gradient(rounded(self.bounds,16),tone(0xf8fafc,0x111827),tone(0xf3f4f6,0x1f2937));
  [tone(0xffffff,0x1f2937) setFill];
  NSRectFill(NSMakeRect(0,0,800,66));
  NSRectFill(NSMakeRect(0,66,176,454));
  [tone(0xe5e7eb,0x374151) setFill];
  NSRectFill(NSMakeRect(0,65,800,1));
  NSRectFill(NSMakeRect(175,66,1,454));
  NSInteger selected = [_tabs indexOfTabViewItem:_tabs.selectedTabViewItem];
  if (selected >= 0 && selected < _navigation.count) {
    NSRect row = NSMakeRect(0,NSMinY(_navigation[selected].frame),175,44);
    [tone(0xeff6ff,0x1e3a5f) setFill];
    NSRectFill(row);
    [rgb(0x3b82f6) setFill];
    NSRectFill(NSMakeRect(173,row.origin.y,2,row.size.height));
  }
  NSBezierPath *card = rounded(NSMakeRect(201,91,574,370),12);
  [tone(0xffffff,0x1f2937) setFill];
  [card fill];
  [tone(0xe5e7eb,0x374151) setStroke];
  [card stroke];
  [NSGraphicsContext restoreGraphicsState];
}
- (void)choosePage:(NSButton *)sender {
  [_tabs selectTabViewItemAtIndex:sender.tag];
  _heading.stringValue = @[@"語音輸入", @"文字處理與 AI", @"歷史與資料", @"視窗控制", @"權限與關於"][sender.tag];
  for (NSButton *b in _navigation) {
    b.state = b == sender;
    b.contentTintColor = b == sender ? tone(0x1d4ed8,0x93c5fd) : tone(0x4b5563,0xd1d5db);
  }
  _notice.stringValue = @"";
  self.needsDisplay = YES;
}
- (instancetype)initWithTarget:(id)target {
  if (!(self = [super initWithFrame:NSMakeRect(0,0,800,518)])) return nil;
  NSTabView *tabs = [[NSTabView alloc] initWithFrame:NSMakeRect(242,148,492,300)];
  _tabs = tabs;
  tabs.tabViewType = NSNoTabsNoBorder;
  tabs.drawsBackground = NO;
  [self addSubview:tabs];
  NSColor *ink = tone(0x111827,0xf3f4f6), *muted = tone(0x4b5563,0x9ca3af);
  NSImageView *gear = [[NSImageView alloc] initWithFrame:NSMakeRect(23,21,23,23)];
  gear.image = symbol(@"gearshape",20);
  gear.contentTintColor = tone(0x2563eb,0x60a5fa);
  [self addSubview:gear];
  label(self,@"設定",NSMakeRect(58,20,225,30),19,NSFontWeightSemibold,ink);
  tool(self,target,@selector(closeSettings:),@"關閉設定",@"xmark",750,18);
  _heading = label(self,@"",NSMakeRect(229,115,474,26),18,NSFontWeightSemibold,ink);
  _notice = label(self,@"",NSMakeRect(207,478,564,23),12,NSFontWeightRegular,muted);

  NSView *input = page(tabs, @"輸入");
  _shortcutSwitch = preference(input,target,@selector(toggleShortcutEnabled:),
                               @"啟用錄音快捷鍵",NSMakeRect(4,12,172,28));
  _shortcutPicker =
      picker(input, target, @selector(pickTrigger:), @"錄音觸發鍵", 10);
  label(input, @"輸入裝置", NSMakeRect(4, 58, 153, 20), 13,
        NSFontWeightRegular, ink);
  _micPicker =
      picker(input, target, @selector(pickedMicrophone:), @"輸入裝置", 50);
  _micPicker.menu.autoenablesItems = NO;
  _micNote = label(input, @"", NSMakeRect(4, 82, 480, 18), 11,
                   NSFontWeightRegular, muted);
  _pasteSwitch = preference(input,target,@selector(outputChanged:),
                            @"輸入到目標欄位",NSMakeRect(4,108,484,28));
  _enterSwitch = preference(input,target,@selector(outputChanged:),
                            @"輸入後按 Enter 送出",NSMakeRect(4,146,484,28));
  _resultCopySettings = button(input, target, @selector(configureCopy:),
                               @"複製快捷鍵…", NSMakeRect(0, 239, 148, 32));


  label(input, @"Apple 語音模式", NSMakeRect(4, 195, 150, 22), 13, NSFontWeightRegular, ink);
  _mode = picker(input, target, @selector(selectMode:), @"Apple 語音模式", 187);
  for (NSArray *row in @[@[@"聽寫（預設）", @"dictation"], @[@"準確", @"accurate"], @[@"快速回應", @"responsive"]]) {
    [_mode addItemWithTitle:row[0]];
    _mode.lastItem.representedObject = row[1];
  }
  button(input, target, @selector(probeAssets:), @"檢查中文語音資產", NSMakeRect(155, 239, 162, 32));
  button(input, target, @selector(installAssets:), @"下載中文語音資產", NSMakeRect(324, 239, 164, 32));
  NSMutableDictionary *items = [NSMutableDictionary dictionary];
  void (^toggle)(NSView *, NSString *, NSString *, CGFloat) =
      ^(NSView *parent, NSString *name, NSString *key, CGFloat y) {
    NSButton *b = preference(parent,target,@selector(changeSetting:),name,NSMakeRect(4,y,484,26));
    b.identifier = key;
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
  label(general, @"點選選單列的 SpeakSlow 圖示，即可開啟控制面板和設定。", NSMakeRect(30, 244, 440, 20), 12, NSFontWeightRegular, muted);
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
  NSArray *icons = @[@"mic", @"sparkles", @"clock.arrow.circlepath", @"macwindow", @"checkmark.shield"];
  NSMutableArray *navigation = [NSMutableArray array];
  for (NSTabViewItem *tab in tabs.tabViewItems) {
    NSInteger i = navigation.count;
    NSButton *b = button(self,self,@selector(choosePage:),tab.label,NSMakeRect(17,79+44*i,155,44));
    b.tag = i;
    b.bordered = NO;
    b.image = symbol(icons[i],15);
    b.imagePosition = NSImageLeading;
    b.alignment = NSTextAlignmentLeft;
    b.font = panelFont(14);
    b.imageHugsTitle = YES;
    b.contentTintColor = muted;
    [navigation addObject:b];
  }
  _navigation = navigation;
  [self choosePage:_navigation.firstObject];
  return self;
}
- (void)showMicrophoneAccess:(NSString *)microphone
               accessibility:(BOOL)trusted {
  _microphone.title = [NSString stringWithFormat:@"麥克風 · %@…", microphone];
  _accessibility.title =
      trusted ? @"輔助使用 · 已允許…" : @"輔助使用 · 未允許…";
}

@end
