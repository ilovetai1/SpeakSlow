#import "history_darwin.h"
#import "comparison_darwin.h"
#import "_cgo_export.h"
#import <AVFoundation/AVFoundation.h>
#import <unistd.h>

void nativeNotice(char *);
static id decode(NSString *json) {
  if (!json)
    return nil;
  return [NSJSONSerialization
      JSONObjectWithData:[json dataUsingEncoding:NSUTF8StringEncoding]
                 options:0
                   error:nil];
}
static NSString *takeString(char *value) {
  if (!value)
    return nil;
  NSString *s = [NSString stringWithUTF8String:value];
  free(value);
  return s;
}
// An accessibility edit can set an unfocused search field without sending
// field-editor notifications. Submit the accepted value as a normal search.
@interface SSHistorySearchField : NSSearchField
@end
@implementation SSHistorySearchField
- (void)setAccessibilityValue:(id)value {
  if (![value isKindOfClass:NSString.class]) {
    [super setAccessibilityValue:value];
    return;
  }
  self.stringValue = value;
  NSText *editor = self.currentEditor;
  if (editor && ![editor.string isEqual:value])
    editor.string = value;
  [self sendAction:self.action to:self.target];
}
@end

@interface SSHistoryWindow () <NSTableViewDataSource, NSTableViewDelegate,
                               NSWindowDelegate, NSSearchFieldDelegate,
                               AVAudioPlayerDelegate>
@end

@implementation SSHistoryWindow {
  NSTableView *_table;
  NSSearchField *_search;
  NSTextView *_body;
  NSTextField *_status, *_retentionNote;
  NSArray<NSButton *> *_retentionButtons;
  SSAppleComparison *_appleComparison;
  NSButton *_compareButton;
  NSButton *_previous, *_next, *_raw, *_final, *_copy, *_retry, *_play;
  NSButton *_polish, *_applyPolish, *_cancelPolish;
  NSBox *_previewBox;
  NSTextView *_candidate;
  NSString *_previewToken, *_service;
  NSDictionary *_previewDetail;
  NSArray<NSDictionary *> *_items;
  NSMutableArray<NSDictionary *> *_anchors;
  NSDictionary *_detail;
  long long _selectedID, _revision, _retryGeneration;
  BOOL _more, _busy, _opening, _showRaw, _applyingPage;
  AVAudioPlayer *_player;
  int _audioFD;
}
- (instancetype)init {
  NSWindow *w = [[NSWindow alloc]
      initWithContentRect:NSMakeRect(0, 0, 780, 510)
                styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                          NSWindowStyleMaskResizable |
                          NSWindowStyleMaskMiniaturizable
                  backing:NSBackingStoreBuffered
                    defer:NO];
  self = [super initWithWindow:w];
  if (!self)
    return nil;
  _audioFD = -1;
  _items = @[];
  _anchors = [NSMutableArray arrayWithObject:@{}];
  w.title = @"SpeakSlow 3 · 歷史";
  w.minSize = NSMakeSize(620, 410);
  w.releasedWhenClosed = NO;
  w.delegate = self;
  [w center];
  _search = [[SSHistorySearchField alloc] init];
  _search.placeholderString = @"搜尋定稿或原文";
  [_search setAccessibilityLabel:@"搜尋歷史"];
  _search.delegate = self;
  _search.target = self;
  _search.action = @selector(submitSearch:);
  _previous = [self button:@"上一頁" action:@selector(previous:)];
  _next = [self button:@"下一頁" action:@selector(next:)];
  _compareButton=[self button:@"辨識模式比較" action:@selector(compareModes:)];
  NSStackView *top =
      [NSStackView stackViewWithViews:@[ _search, _previous, _next, _compareButton ]];
  _table = [[NSTableView alloc] init];
  _table.delegate = self;
  _table.dataSource = self;
  _table.allowsMultipleSelection = NO;
  _table.rowHeight = 26;
  _table.usesAlternatingRowBackgroundColors = YES;
  [_table setAccessibilityLabel:@"歷史紀錄"];
  NSTableColumn *date = [[NSTableColumn alloc] initWithIdentifier:@"date"];
  date.title = @"時間";
  date.width = 170;
  date.resizingMask = NSTableColumnUserResizingMask;
  NSTableColumn *preview =
      [[NSTableColumn alloc] initWithIdentifier:@"preview"];
  preview.title = @"定稿摘要";
  preview.width = 500;
  preview.resizingMask =
      NSTableColumnAutoresizingMask | NSTableColumnUserResizingMask;
  [_table addTableColumn:date];
  [_table addTableColumn:preview];
  _table.columnAutoresizingStyle = NSTableViewLastColumnOnlyAutoresizingStyle;
  NSScrollView *list = [NSScrollView new];
  list.hasVerticalScroller = YES;
  list.borderType = NSBezelBorder;
  list.documentView = _table;
  _final = [self button:@"定稿" action:@selector(finalText:)];
  _raw = [self button:@"辨識原文" action:@selector(rawText:)];
  [_final setButtonType:NSButtonTypePushOnPushOff];
  [_raw setButtonType:NSButtonTypePushOnPushOff];
  _copy = [self button:@"複製" action:@selector(copyText:)];
  _play = [self button:@"播放錄音" action:@selector(play:)];
  _retry = [self button:@"重新辨識" action:@selector(retry:)];
  _polish = [self button:@"重新潤稿" action:@selector(preview:)];
  _applyPolish = [self button:@"套用此定稿" action:@selector(applyPreview:)];
  _cancelPolish = [self button:@"取消潤稿" action:@selector(cancelPreview:)];
  NSStackView *actions = [NSStackView stackViewWithViews:@[
    _final, _raw, _copy, _play, _retry, _polish, _applyPolish, _cancelPolish
  ]];
  actions.distribution = NSStackViewDistributionGravityAreas;
  NSScrollView *document = [NSTextView scrollableTextView];
  document.borderType = NSBezelBorder;
  _body = (NSTextView *)document.documentView;
  _body.editable = NO;
  _body.richText = NO;
  _body.selectable = YES;
  _body.font = [NSFont systemFontOfSize:15];
  _body.textContainerInset = NSMakeSize(8, 8);
  [_body setAccessibilityLabel:@"歷史文字"];
  NSScrollView *candidateScroll = [NSTextView scrollableTextView];
  _candidate = (NSTextView *)candidateScroll.documentView;
  _candidate.editable = NO;
  _candidate.richText = NO;
  _candidate.font = _body.font;
  _candidate.textContainerInset = _body.textContainerInset;
  [_candidate setAccessibilityLabel:@"潤稿候選文字"];
  _previewBox = [NSBox new];
  _previewBox.title = @"潤稿預覽";
  _previewBox.contentView = candidateScroll;
  NSStackView *comparison =
      [NSStackView stackViewWithViews:@[ document, _previewBox ]];
  comparison.alignment = NSLayoutAttributeHeight;
  comparison.distribution = NSStackViewDistributionFillEqually;
  _status = [NSTextField labelWithString:@""];
  [_status setAccessibilityLabel:@"歷史狀態"];
  NSMutableArray<NSButton *> *choices = [NSMutableArray array];
  for (NSNumber *n in @[ @7, @30, @90, @0 ]) {
    NSString *name =
        n.intValue ? [NSString stringWithFormat:@"%@ 天", n] : @"永久";
    NSButton *button = [NSButton radioButtonWithTitle:name
                                               target:self
                                               action:@selector(retention:)];
    button.tag = n.intValue;
    [choices addObject:button];
  }
  _retentionButtons = choices;
  _retentionNote = [NSTextField labelWithString:@""];
  [_retentionNote setAccessibilityLabel:@"保存期限狀態"];
  NSMutableArray *controls = [NSMutableArray
      arrayWithObject:[NSTextField labelWithString:@"錄音保留期限"]];
  [controls addObjectsFromArray:choices];
  [controls addObject:_retentionNote];
  NSStackView *retention = [NSStackView stackViewWithViews:controls];
  retention.distribution = NSStackViewDistributionGravityAreas;
  retention.toolTip =
      @"下次開啟候選程式時，依期限清理本資料夾內已保存的錄音，保留歷史文字。";
  NSView *root = w.contentView;
  for (NSView *v in @[ top, list, actions, comparison, _status, retention ]) {
    v.translatesAutoresizingMaskIntoConstraints = NO;
    [root addSubview:v];
    [v.leadingAnchor constraintEqualToAnchor:root.leadingAnchor constant:16]
        .active = YES;
    [v.trailingAnchor constraintEqualToAnchor:root.trailingAnchor constant:-16]
        .active = YES;
  }
  [NSLayoutConstraint activateConstraints:@[
    [top.topAnchor constraintEqualToAnchor:root.topAnchor constant:14],
    [list.topAnchor constraintEqualToAnchor:top.bottomAnchor constant:8],
    [list.heightAnchor constraintEqualToAnchor:root.heightAnchor
                                    multiplier:.37],
    [actions.topAnchor constraintEqualToAnchor:list.bottomAnchor constant:8],
    [comparison.topAnchor constraintEqualToAnchor:actions.bottomAnchor
                                         constant:8],
    [_status.topAnchor constraintEqualToAnchor:comparison.bottomAnchor
                                      constant:6],
    [retention.topAnchor constraintEqualToAnchor:_status.bottomAnchor
                                        constant:4],
    [retention.bottomAnchor constraintEqualToAnchor:root.bottomAnchor
                                           constant:-10]
  ]];
  [self renderDetail];
  return self;
}
- (NSButton *)button:(NSString *)title action:(SEL)action {
  return [NSButton buttonWithTitle:title target:self action:action];
}
- (void)refreshRetention {
  NSDictionary *data = decode(takeString(goAudioRetention()));
  BOOL readable = [data[@"readable"] boolValue];
  double days = [data[@"days"] doubleValue];
  BOOL listed = NO;
  for (NSButton *button in _retentionButtons) {
    BOOL selected = readable && days == button.tag;
    listed |= selected;
    button.state = selected ? NSControlStateValueOn : NSControlStateValueOff;
  }
  NSDictionary *startup = [data[@"startup"] isKindOfClass:NSDictionary.class]
                              ? data[@"startup"]
                              : nil;
  if (!readable)
    _retentionNote.stringValue = @"無法讀取期限，請重新選擇";
  else if ([startup[@"failed"] intValue])
    _retentionNote.stringValue =
        [NSString stringWithFormat:@"有 %@ 個音檔清理失敗", startup[@"failed"]];
  else if ([startup[@"invalid"] boolValue])
    _retentionNote.stringValue = @"本次啟動未清理音檔";
  else if (!listed)
    _retentionNote.stringValue =
        [NSString stringWithFormat:@"目前為 %g 天", days];
  else if ([startup[@"removed"] intValue])
    _retentionNote.stringValue = [NSString
        stringWithFormat:@"本次啟動已清理 %@ 個到期音檔", startup[@"removed"]];
  else
    _retentionNote.stringValue = @"下次啟動生效";
}
- (void)retention:(NSButton *)sender {
  BOOL saved = goSetAudioRetention((int)sender.tag) != 0;
  [self refreshRetention];
  _retentionNote.stringValue =
      saved ? @"已儲存，下次啟動生效" : @"期限儲存失敗";
}
- (void)openHistoryBusy:(BOOL)busy {
  [self refreshRetention];
  _busy = busy;
  _opening = YES;
  [self requestPage];
}
- (void)requestPage {
  [NSObject cancelPreviousPerformRequestsWithTarget:self
                                           selector:@selector(requestPage)
                                             object:nil];
  NSDictionary *anchor = _anchors.lastObject;
  NSString *key = [anchor[@"created"] isKindOfClass:NSString.class]
                      ? anchor[@"created"]
                      : nil;
  goRequestHistoryPage((char *)_search.stringValue.UTF8String,
                       [anchor[@"id"] longLongValue], (char *)key.UTF8String,
                       ++_revision);
}
- (void)changePage {
  [self discardPreview];
  [self renderDetail];
  [self requestPage];
}
- (void)submitSearch:(id)sender {
  [_anchors setArray:@[ @{} ]];
  [self changePage];
}
- (void)controlTextDidChange:(NSNotification *)note {
  if (note.object != _search)
    return;
  ++_revision;
  goCancelHistoryRead();
  [_anchors setArray:@[ @{} ]];
  [self stopPlayback];
  [self clearRows];
  [NSObject cancelPreviousPerformRequestsWithTarget:self
                                           selector:@selector(requestPage)
                                             object:nil];
  [self performSelector:@selector(requestPage) withObject:nil afterDelay:.15];
}
- (void)clearRows {
  [_appleComparison close];
  [self discardPreview];
  _items = @[];
  _selectedID = 0;
  _detail = nil;
  _showRaw = NO;
  _more = NO;
  [_table reloadData];
  [self renderDetail];
}
- (void)receivedPage:(NSString *)json revision:(long long)revision {
  if (revision != _revision)
    return;
  NSDictionary *page = decode(json);
  if (!page) {
    [self stopPlayback];
    [self clearRows];
    _status.stringValue = @"歷史讀取失敗";
    nativeNotice("歷史讀取失敗");
    _opening = NO;
    return;
  }
  long long keep = _selectedID;
  _items = page[@"items"];
  _more = [page[@"more"] boolValue];
  _applyingPage = YES;
  [_table reloadData];
  NSInteger idx = 0;
  for (NSUInteger i = 0; i < _items.count; i++) {
    if ([_items[i][@"id"] longLongValue] == keep) {
      idx = (NSInteger)i;
      break;
    }
  }
  if (_items.count)
    [_table selectRowIndexes:[NSIndexSet indexSetWithIndex:idx]
        byExtendingSelection:NO];
  _applyingPage = NO;
  [self selectRow];
  if (!_items.count)
    _status.stringValue =
        _search.stringValue.length ? @"沒有符合的紀錄" : @"尚無紀錄";
  if (_opening) {
    _opening = NO;
    [NSApp activate];
    [self.window makeKeyAndOrderFront:nil];
  }
}
- (NSInteger)numberOfRowsInTableView:(NSTableView *)view {
  return _items.count;
}
- (NSView *)tableView:(NSTableView *)view
    viewForTableColumn:(NSTableColumn *)column
                   row:(NSInteger)row {
  if (row < 0 || row >= (NSInteger)_items.count)
    return nil;
  NSTextField *label = [view makeViewWithIdentifier:column.identifier
                                              owner:self];
  if (!label) {
    label = [NSTextField labelWithString:@""];
    label.identifier = column.identifier;
    label.lineBreakMode = NSLineBreakByTruncatingTail;
  }
  label.stringValue = _items[row][column.identifier] ?: @"";
  return label;
}
- (void)tableViewSelectionDidChange:(NSNotification *)note {
  if (!_applyingPage)
    [self selectRow];
}
- (void)compareModes:(id)sender {
  if (!_selectedID || ![_detail[@"hasAudio"] boolValue]) return;
  [self stopPlayback];
  if (!_appleComparison) _appleComparison=[SSAppleComparison new];
  [_appleComparison showForRecord:_selectedID];
}
- (void)comparisonProgress:(long long)gen completed:(int)n profile:(NSString *)profile {
  [_appleComparison progress:gen completed:n profile:profile];
}
- (void)comparisonResult:(long long)gen data:(NSString *)data {
  [_appleComparison finished:gen result:decode(data)];
}
- (void)selectRow {
  NSInteger row = _table.selectedRow;
  long long next = 0;
  if (row >= 0 && row < (NSInteger)_items.count)
    next = [_items[row][@"id"] longLongValue];
  if (_selectedID != next) {
    [_appleComparison close];
    [self discardPreview];
    [self stopPlayback];
    _showRaw = NO;
    _status.stringValue = @"";
  }
  _selectedID = next;
  _detail = next ? decode(takeString(goHistoryDetail(next))) : nil;
  [self refreshService];
  if ([_detail[@"missingAudio"] boolValue])
    _status.stringValue = @"錄音檔已不存在，歷史文字仍保留";
  if (next && !_detail)
    _status.stringValue = @"歷史內容讀取失敗";
  [self renderDetail];
}
- (void)renderDetail {
  NSDictionary *display = _previewDetail ?: _detail;
  BOOL hasRaw = [display[@"raw"] length] > 0,
       hasAudio = [_detail[@"hasAudio"] boolValue];
  if (!hasRaw)
    _showRaw = NO;
  _raw.enabled = hasRaw;
  _final.enabled = _detail != nil;
  _raw.state = _showRaw;
  _final.state = _detail && !_showRaw;
  NSString *content = display[_showRaw ? @"raw" : @"final"] ?: @"";
  if (![_body.string isEqual:content])
    _body.string = content;
  _copy.enabled = _body.string.length > 0;
  _play.enabled = hasAudio;
  _compareButton.enabled = hasAudio && !_busy;
  _retry.enabled = hasAudio && !_busy;
  BOOL pending = _previewToken != nil,
       ready = pending && _candidate.string.length;
  _polish.hidden = pending;
  _copy.hidden = _play.hidden = _retry.hidden = pending;
  _polish.enabled = _service.length && [_detail[@"canPolish"] boolValue];
  _applyPolish.hidden = !ready;
  _cancelPolish.hidden = !pending;
  _previewBox.hidden = !ready;
  _previous.enabled = _anchors.count > 1;
  _next.enabled = _more;
}
- (void)refreshService {
  _service = takeString(goHistoryPolishService());
  NSDictionary *labels = @{
    @"apple_on_device" : @"本機 Apple",
    @"ollama" : @"本機 Ollama",
    @"openai" : @"OpenAI",
    @"deepseek" : @"DeepSeek",
    @"gemini" : @"Gemini",
    @"custom" : @"自訂服務"
  };
  NSString *label = _service ? labels[_service] : nil;
  _polish.title = label ? [NSString stringWithFormat:@"重新潤稿（%@）", label]
                        : @"重新潤稿";
  if (!label)
    _service = nil;
}
- (void)discardPreview {
  if (_previewToken)
    goDiscardHistoryPreview((char *)_previewToken.UTF8String);
  _previewToken = nil;
  _previewDetail = nil;
  _candidate.string = @"";
}
- (void)cancelPreview:(id)sender {
  [self discardPreview];
  [self selectRow];
  _status.stringValue = @"已取消潤稿";
}
- (void)preview:(id)sender {
  if (!_selectedID || !_service || _previewToken)
    return;
  [self stopPlayback];
  _showRaw = NO;
  _previewToken = takeString(
      goBeginHistoryPreview(_selectedID, (char *)_service.UTF8String));
  _status.stringValue = _previewToken ? @"正在產生潤稿預覽" : @"無法開始潤稿";
  [self renderDetail];
}
- (void)receivedPreview:(NSString *)json token:(NSString *)token {
  if (![_previewToken isEqual:token])
    return;
  NSDictionary *reply = decode(json);
  NSString *candidate = reply[@"candidate"];
  if (candidate.length) {
    _previewDetail = reply;
    _candidate.string = candidate;
    _status.stringValue = @"請比較目前定稿與預覽，再決定是否套用";
  } else {
    [self discardPreview];
    [self selectRow];
    _status.stringValue = reply[@"issue"] ?: @"無法讀取預覽，原有定稿已保留";
  }
  [self renderDetail];
}
- (void)applyPreview:(id)sender {
  if (!_previewToken || !_candidate.string.length)
    return;
  NSString *error = takeString(
      goApplyHistoryPreview(_selectedID, (char *)_previewToken.UTF8String));
  [self discardPreview];
  _showRaw = NO;
  [self selectRow];
  _status.stringValue = error ?: @"已更新此筆定稿";
  [self requestPage];
}
- (void)previous:(id)sender {
  if (_anchors.count <= 1)
    return;
  [_anchors removeLastObject];
  [self changePage];
}
- (void)next:(id)sender {
  if (!_more || !_items.count)
    return;
  NSDictionary *last = _items.lastObject;
  [_anchors addObject:@{
    @"id" : last[@"id"],
    @"created" : last[@"created"] ?: NSNull.null
  }];
  _next.enabled = NO;
  [self changePage];
}
- (void)rawText:(id)sender {
  _showRaw = YES;
  [self renderDetail];
}
- (void)finalText:(id)sender {
  _showRaw = NO;
  [self renderDetail];
}
- (void)copyText:(id)sender {
  NSPasteboard *board = NSPasteboard.generalPasteboard;
  [board clearContents];
  _status.stringValue = [board setString:_body.string
                                 forType:NSPasteboardTypeString]
                            ? @"已複製"
                            : @"複製失敗";
}
- (void)retry:(id)sender {
  if (!_selectedID)
    return;
  [self stopPlayback];
  _retryGeneration = goRetryHistory(_selectedID);
  if (_retryGeneration) {
    _retry.enabled = NO;
    _status.stringValue = @"重新辨識中";
  } else
    _status.stringValue = @"已有工作進行中";
}
- (void)jobState:(NSString *)message active:(BOOL)active {
  _busy = active;
  _compareButton.enabled = [_detail[@"hasAudio"] boolValue] && !active;
  _retry.enabled = [_detail[@"hasAudio"] boolValue] && !active;
  if (!self.window.visible)
    return;
  if (!_previewToken)
    _status.stringValue = message;
  if (!active)
    [self requestPage];
}
- (void)stopPlayback {
  _player.delegate = nil;
  [_player stop];
  _player = nil;
  if (_audioFD >= 0) {
    close(_audioFD);
    _audioFD = -1;
  }
  _play.title = @"播放錄音";
}
- (void)play:(id)sender {
  if (_player) {
    [self stopPlayback];
    _status.stringValue = @"已停止播放";
    return;
  }
  _audioFD = goHistoryAudio(_selectedID);
  if (_audioFD < 0) {
    _status.stringValue = @"無法開啟這筆錄音，請確認音檔仍存在";
    return;
  }
  NSURL *url = [NSURL
      fileURLWithPath:[NSString stringWithFormat:@"/dev/fd/%d", _audioFD]];
  _player = [[AVAudioPlayer alloc] initWithContentsOfURL:url
                                            fileTypeHint:nil
                                                   error:nil];
  _player.delegate = self;
  if (![_player play]) {
    [self stopPlayback];
    _status.stringValue = @"錄音無法播放";
    return;
  }
  _play.title = @"停止播放";
  _status.stringValue = @"播放中";
}
- (void)audioPlayerDidFinishPlaying:(AVAudioPlayer *)player
                       successfully:(BOOL)ok {
  if (player != _player)
    return;
  [self stopPlayback];
  _status.stringValue = ok ? @"播放完畢" : @"播放中斷";
}
- (void)audioPlayerDecodeErrorDidOccur:(AVAudioPlayer *)player
                                 error:(NSError *)error {
  if (player != _player)
    return;
  [self stopPlayback];
  _status.stringValue = @"錄音無法解碼";
}
- (void)windowWillClose:(NSNotification *)note {
  if (_retryGeneration) {
    goCancelHistoryJob(_retryGeneration);
    _retryGeneration = 0;
  }
  ++_revision;
  goCancelHistoryRead();
  _opening = NO;
  [NSObject cancelPreviousPerformRequestsWithTarget:self];
  [self stopPlayback];
  _search.stringValue = @"";
  [_anchors setArray:@[ @{} ]];
  [self clearRows];
  _status.stringValue = @"";
}
@end
