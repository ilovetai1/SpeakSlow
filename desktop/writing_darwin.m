#import "writing_darwin.h"
#import "ollama_darwin.h"
#import "learning_darwin.h"
#import "dictionary_darwin.h"
#import "dictionary_files_darwin.h"
#import "_cgo_export.h"

@interface SSWritingWindow () <NSTabViewDelegate>
@end

@implementation SSWritingWindow {
  NSWindow *_window;
  NSPopUpButton *_profiles, *_apps, *_styles;
  NSTextView *_instruction;
  NSTextField *_status;
  NSButton *_save;
  NSView *_writingPane;
  SSCorrectionReview *_learning;
  SSDictionaryEditor *_dictionary;
  SSDictionaryFiles *_files;
  SSOllamaView *_ollama;
  NSTabView *_tabs;
  NSMutableDictionary *_mappings;
}
static NSArray *profileChoices(void) {
  return @[
    @[ @"neutral", @"一般整理" ], @[ @"message", @"訊息" ],
    @[ @"email", @"郵件" ], @[ @"note", @"筆記" ], @[ @"auto", @"依 App 設定" ]
  ];
}
- (void)label:(NSString *)s at:(CGFloat)y {
  NSTextField *f = [NSTextField labelWithString:s];
  f.frame = NSMakeRect(16, y, 115, 22);
  [_writingPane addSubview:f];
}
- (NSPopUpButton *)picker:(NSString *)name frame:(NSRect)frame action:(SEL)sel {
  NSPopUpButton *p = [[NSPopUpButton alloc] initWithFrame:frame pullsDown:NO];
  [p setAccessibilityLabel:name];
  p.target = self;
  p.action = sel;
  [_writingPane addSubview:p];
  return p;
}
- (void)build {
  _window = [[NSWindow alloc]
      initWithContentRect:NSMakeRect(0, 0, 560, 430)
                styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
                  backing:NSBackingStoreBuffered
                    defer:NO];
  _window.title = @"SpeakSlow 3 · 寫作設定";
  _window.releasedWhenClosed = NO;
  _tabs = [[NSTabView alloc] initWithFrame:NSInsetRect(_window.contentView.bounds, 7, 6)];
  NSTabViewItem *style = [[NSTabViewItem alloc] initWithIdentifier:@"style"];
  style.label = @"寫作格式";
  _writingPane = [[NSView alloc] initWithFrame:_tabs.contentRect];
  style.view = _writingPane;
  [_tabs addTabViewItem:style];
  NSTabViewItem *review = [[NSTabViewItem alloc] initWithIdentifier:@"review"];
  review.label = @"審核改詞";
  _learning = [[SSCorrectionReview alloc] initWithFrame:_tabs.contentRect];
  review.view = _learning;
  [_tabs addTabViewItem:review];
  NSTabViewItem *dictionary = [[NSTabViewItem alloc] initWithIdentifier:@"dictionary"];
  dictionary.label = @"替換字典";
  _dictionary = [[SSDictionaryEditor alloc] initWithFrame:_tabs.contentRect];
  dictionary.view = _dictionary;
  [_tabs addTabViewItem:dictionary];
  NSTabViewItem *files = [[NSTabViewItem alloc] initWithIdentifier:@"dictionaryFiles"];
  files.label = @"字典檔案";
  _files = [[SSDictionaryFiles alloc] initWithFrame:_tabs.contentRect];
  files.view = _files;
  [_tabs addTabViewItem:files];
  NSTabViewItem *models=[[NSTabViewItem alloc] initWithIdentifier:@"ollama"];
  models.label=@"本機模型";
  _ollama=[[SSOllamaView alloc] initWithFrame:_tabs.contentRect];models.view=_ollama;[_tabs addTabViewItem:models];
  _tabs.delegate = self;
  [_window.contentView addSubview:_tabs];
  [self label:@"預設寫作格式" at:330];
  _profiles = [self picker:@"預設寫作格式"
                     frame:NSMakeRect(135, 327, 225, 28)
                    action:@selector(profileChanged:)];
  [self label:@"依 App 設定" at:293];
  _apps = [self picker:@"應用程式"
                 frame:NSMakeRect(135, 290, 207, 28)
                action:@selector(appChanged:)];
  _styles = [self picker:@"App 寫作格式"
                   frame:NSMakeRect(346, 290, 158, 28)
                  action:@selector(styleChanged:)];
  for (NSArray *row in profileChoices()) {
    [_profiles addItemWithTitle:row[1]];
    _profiles.lastItem.representedObject = row[0];
    if (![row[0] isEqual:@"auto"]) {
      [_styles addItemWithTitle:row[1]];
      _styles.lastItem.representedObject = row[0];
    }
  }
  [self label:@"潤稿提示詞" at:255];
  NSScrollView *scroll = [NSTextView scrollableTextView];
  scroll.frame = NSMakeRect(16, 59, 488, 191);
  scroll.borderType = NSBezelBorder;
  _instruction = (NSTextView *)scroll.documentView;
  _instruction.richText = NO;
  _instruction.automaticQuoteSubstitutionEnabled = NO;
  _instruction.automaticDashSubstitutionEnabled = NO;
  _instruction.font = [NSFont systemFontOfSize:14];
  _instruction.textContainerInset = NSMakeSize(6, 6);
  [_instruction setAccessibilityLabel:@"潤稿提示詞"];
  [_writingPane addSubview:scroll];
  _status = [NSTextField labelWithString:@""];
  _status.frame = NSMakeRect(16, 19, 344, 24);
  [_writingPane addSubview:_status];
  _save = [NSButton buttonWithTitle:@"儲存寫作設定"
                             target:self
                             action:@selector(save:)];
  _save.frame = NSMakeRect(364, 12, 143, 34);
  [_writingPane addSubview:_save];
  [_window center];
}
- (void)tabView:(NSTabView *)tabView didSelectTabViewItem:(NSTabViewItem *)item {
  [_files resetReview];
  if (item.view == _ollama) [_ollama readSettings];
  if (item.view == _dictionary) [_dictionary refresh];
  if (item.view == _learning) [_learning refresh:nil];
}
- (void)showOllama:(NSString *)action model:(NSString *)model {
  [self show]; [_tabs selectTabViewItemWithIdentifier:@"ollama"];[_ollama readSettings];
  if(action)[_ollama begin:action model:model];
}
- (void)ollamaFinished:(NSDictionary *)result {[_ollama finished:result];}
- (void)showDictionary {
  [self show];
  [_tabs selectTabViewItemWithIdentifier:@"dictionary"];
}
- (void)show {
  if (!_window)
    [self build];
  if (!_window.visible) {
    [_files resetReview];
    if(_tabs.selectedTabViewItem.view==_ollama)[_ollama readSettings];
    if (_tabs.selectedTabViewItem.view == _dictionary) [_dictionary refresh];
    if (_tabs.selectedTabViewItem.view == _learning) [_learning refresh:nil];
    char *raw = goWritingPreferences();
    NSDictionary *prefs =
        raw ? [NSJSONSerialization
                  JSONObjectWithData:[NSData dataWithBytes:raw
                                                    length:strlen(raw)]
                             options:0
                               error:nil]
            : nil;
    free(raw);
    _save.enabled = prefs != nil;
    _status.stringValue = prefs ? @"" : @"寫作設定讀取失敗";
    _instruction.string = prefs[@"instruction"] ?: @"";
    _mappings = [prefs[@"apps"] isKindOfClass:NSDictionary.class]
                    ? [prefs[@"apps"] mutableCopy]
                    : [NSMutableDictionary new];
    NSInteger index = [_profiles
        indexOfItemWithRepresentedObject:prefs[@"profile"] ?: @"neutral"];
    [_profiles selectItemAtIndex:index >= 0 ? index : 0];
    NSMutableDictionary *names = [NSMutableDictionary new];
    for (NSString *id in _mappings)
      names[id] = id;
    for (NSRunningApplication *app in NSWorkspace.sharedWorkspace
             .runningApplications)
      if (app.activationPolicy == NSApplicationActivationPolicyRegular &&
          app.bundleIdentifier.length)
        names[app.bundleIdentifier] = app.localizedName ?: app.bundleIdentifier;
    [_apps removeAllItems];
    for (NSString *id in
         [names.allKeys sortedArrayUsingSelector:@selector(compare:)]) {
      NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:names[id]
                                                    action:NULL
                                             keyEquivalent:@""];
      item.representedObject = id;
      item.toolTip = id;
      [_apps.menu addItem:item];
    }
    [_apps selectItemAtIndex:(_apps.numberOfItems ? 0 : -1)];
    [self profileChanged:nil];
  }
  [_window makeKeyAndOrderFront:nil];
}
- (void)profileChanged:(id)sender {
  BOOL available = [_profiles.selectedItem.representedObject isEqual:@"auto"] &&
                   _apps.numberOfItems;
  _apps.enabled = available;
  _styles.enabled = available;
  [self appChanged:nil];
}
- (void)appChanged:(id)sender {
  NSString *id = _apps.selectedItem.representedObject;
  NSString *style = id ? _mappings[id] : nil;
  NSInteger index =
      [_styles indexOfItemWithRepresentedObject:style ?: @"neutral"];
  [_styles selectItemAtIndex:index >= 0 ? index : 0];
}
- (void)styleChanged:(id)sender {
  NSString *id = _apps.selectedItem.representedObject;
  if (id)
    _mappings[id] = _styles.selectedItem.representedObject;
}
- (void)save:(id)sender {
  NSDictionary *prefs = @{
    @"profile" : _profiles.selectedItem.representedObject,
    @"apps" : _mappings,
    @"instruction" : _instruction.string
  };
  NSData *data = [NSJSONSerialization dataWithJSONObject:prefs
                                                 options:0
                                                   error:nil];
  NSString *json = data ? [[NSString alloc] initWithData:data
                                                encoding:NSUTF8StringEncoding]
                        : nil;
  int result = json ? goSaveWritingPreferences((char *)json.UTF8String) : 0;
  _status.stringValue = result == 1    ? @"寫作設定已儲存"
                        : result == -1 ? @"潤稿提示詞不可為空"
                                       : @"寫作設定未儲存";
}
@end
