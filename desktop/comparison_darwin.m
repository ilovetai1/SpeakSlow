#import "comparison_darwin.h"
#import "_cgo_export.h"

static NSString *profileLabel(NSString *p) {
  if ([p isEqual:@"dictation"])
    return @"DictationTranscriber";
  return [p isEqual:@"responsive"] ? @"SpeechTranscriber（即時回饋）"
                                   : @"SpeechTranscriber（完整上下文）";
}
static NSString *timing(id number) {
  return [number isKindOfClass:NSNumber.class]
             ? [NSString stringWithFormat:@"%.1f ms", [number doubleValue]]
             : @"未出字";
}
@implementation SSAppleComparison {
  long long _row, _generation;
  NSButton *_accurate, *_responsive;
  NSButton *_reverse, *_start, *_cancel;
  NSTextField *_status;
  NSTextView *_reference;
  NSMutableArray<NSTextField *> *_titles, *_metrics, *_scores;
  NSMutableArray<NSTextView *> *_texts;
  NSArray *_results;
}
- (NSTextField *)label:(NSString *)value frame:(NSRect)rect {
  NSTextField *f = [NSTextField labelWithString:value];
  f.frame = rect;
  [self.window.contentView addSubview:f];
  return f;
}
- (NSTextView *)textArea:(NSString *)name
                   frame:(NSRect)rect
                editable:(BOOL)edit {
  NSScrollView *scroll = [NSTextView scrollableTextView];
  scroll.frame = rect;
  scroll.borderType = NSBezelBorder;
  NSTextView *v = (NSTextView *)scroll.documentView;
  v.allowsUndo = NO;
  v.richText = NO;
  v.editable = edit;
  v.selectable = YES;
  v.font = [NSFont systemFontOfSize:15];
  v.textContainerInset = NSMakeSize(6, 6);
  [v setAccessibilityLabel:name];
  [self.window.contentView addSubview:scroll];
  return v;
}
- (instancetype)init {
  NSWindow *w = [[NSWindow alloc]
      initWithContentRect:NSMakeRect(0, 0, 780, 480)
                styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
                  backing:NSBackingStoreBuffered
                    defer:NO];
  self = [super initWithWindow:w];
  if (!self)
    return nil;
  w.title = @"SpeakSlow 3 · 辨識模式比較";
  w.releasedWhenClosed = NO;
  w.delegate = self;
  [self label:@"以錄音速度依序重播，約需錄音長度的兩倍。兩欄顯示各模型的原文。"
        frame:NSMakeRect(16, 438, 745, 26)];
  _accurate = [NSButton radioButtonWithTitle:@"完整上下文"
                                      target:self
                                      action:@selector(selectSpeech:)];
  _responsive = [NSButton radioButtonWithTitle:@"即時回饋"
                                        target:self
                                        action:@selector(selectSpeech:)];
  _accurate.frame = NSMakeRect(16, 398, 116, 32);
  _responsive.frame = NSMakeRect(138, 398, 99, 32);
  [w.contentView addSubview:_accurate];
  [w.contentView addSubview:_responsive];
  _reverse = [NSButton checkboxWithTitle:@"先執行 Dictation"
                                  target:nil
                                  action:nil];
  _reverse.frame = NSMakeRect(251, 399, 175, 30);
  [w.contentView addSubview:_reverse];
  _start = [NSButton buttonWithTitle:@"開始比較"
                              target:self
                              action:@selector(start:)];
  _start.frame = NSMakeRect(547, 398, 108, 32);
  [w.contentView addSubview:_start];
  _cancel = [NSButton buttonWithTitle:@"取消比較"
                               target:self
                               action:@selector(cancel:)];
  _cancel.frame = NSMakeRect(658, 398, 108, 32);
  [w.contentView addSubview:_cancel];
  _status = [self label:@"" frame:NSMakeRect(16, 361, 746, 27)];
  [_status setAccessibilityLabel:@"模式比較狀態"];
  [self label:@"參考文字（選填；計分忽略標點及空白，保留繁簡差異）"
        frame:NSMakeRect(16, 327, 740, 26)];
  _reference = [self textArea:@"比較參考文字"
                        frame:NSMakeRect(16, 274, 748, 52)
                     editable:YES];
  _reference.delegate = self;
  _titles = [NSMutableArray new];
  _metrics = [NSMutableArray new];
  _scores = [NSMutableArray new];
  _texts = [NSMutableArray new];
  for (int i = 0; i < 2; i++) {
    CGFloat x = 16 + i * 380;
    [_titles addObject:[self label:@"" frame:NSMakeRect(x, 232, 369, 25)]];
    NSTextField *metrics = [NSTextField wrappingLabelWithString:@""];
    metrics.frame = NSMakeRect(x, 176, 365, 52);
    metrics.toolTip =
        @"首次文字從供音開始計算，包含開頭靜音；最後一項只量到辨識定稿。";
    [metrics setAccessibilityLabel:i ? @"第二輪時間" : @"第一輪時間"];
    [w.contentView addSubview:metrics];
    [_metrics addObject:metrics];
    [_texts addObject:[self textArea:i ? @"第二輪原文" : @"第一輪原文"
                               frame:NSMakeRect(x, 47, 368, 126)
                            editable:NO]];
    NSTextField *score = [self label:@"" frame:NSMakeRect(x, 12, 370, 26)];
    [score setAccessibilityLabel:i ? @"第二輪字元錯誤率" : @"第一輪字元錯誤率"];
    [_scores addObject:score];
  }
  [w center];
  return self;
}
- (void)clearResults {
  _results = nil;
  _status.toolTip = nil;
  for (int i = 0; i < 2; i++) {
    _titles[i].stringValue = @"";
    _metrics[i].stringValue = @"";
    _scores[i].stringValue = @"";
    _texts[i].string = @"";
  }
}
- (void)selectSpeech:(NSButton *)sender {
  _accurate.state = sender == _accurate;
  _responsive.state = sender == _responsive;
}
- (void)controls {
  _start.enabled = _accurate.enabled = _responsive.enabled = _reverse.enabled =
      !_generation;
  _cancel.enabled = _generation != 0;
}
- (void)showForRecord:(long long)record {
  if (_row != record || !self.window.visible) {
    [self clearResults];
    _reference.string = @"";
    _status.stringValue = @"";
    _row = record;
    [self selectSpeech:_accurate];
    _reverse.state = NSControlStateValueOff;
  }
  [self controls];
  [self.window makeKeyAndOrderFront:nil];
}
- (void)start:(id)sender {
  if (_generation || !_row)
    return;
  [self clearResults];
  _generation = goStartHistoryComparison(
      _row,
      _responsive.state == NSControlStateValueOn ? "responsive" : "accurate",
      _reverse.state == NSControlStateValueOn);
  _status.stringValue =
      _generation ? @"正在讀取錄音" : @"已有工作進行中，請稍後重試";
  [self controls];
}
- (void)cancel:(id)sender {
  if (_generation) {
    goCancelHistoryJob(_generation);
    _cancel.enabled = NO;
    _status.stringValue = @"正在取消比較";
  }
}
- (void)progress:(long long)generation
       completed:(int)completed
         profile:(NSString *)profile {
  if (_generation != generation || !_cancel.enabled)
    return;
  _status.stringValue =
      [NSString stringWithFormat:@"正在比較 %@（已完成 %d／2）",
                                 profileLabel(profile), completed];
}
- (void)finished:(long long)generation result:(NSDictionary *)result {
  if (_generation != generation)
    return;
  _generation = 0;
  [self controls];
  [self clearResults];
  if (result[@"Issue"] || [result[@"Passes"] count] != 2) {
    _status.stringValue = result[@"Issue"] ?: @"比較結果讀取失敗";
    return;
  }
  _results = result[@"Passes"];
  _status.toolTip = result[@"SourceSHA256"];
  BOOL anyError = NO;
  for (int i = 0; i < 2; i++) {
    NSDictionary *r = _results[i];
    _titles[i].stringValue = profileLabel(r[@"Profile"]);
    if ([r[@"Issue"] length]) {
      anyError = YES;
      _metrics[i].stringValue = r[@"Issue"];
      continue;
    }
    _texts[i].string = r[@"Text"] ?: @"";
    _metrics[i].stringValue = [NSString
        stringWithFormat:@"準備 %@　首次文字 %@\n音訊結束到定稿 %@",
                         timing(r[@"PrepareMS"]), timing(r[@"FirstTextMS"]),
                         timing(r[@"AudioEndToFinalMS"])];
    if (!_texts[i].string.length)
      _metrics[i].stringValue =
          [_metrics[i].stringValue stringByAppendingString:@"　未辨識到文字"];
  }
  _status.stringValue =
      anyError ? @"比較有未完成項目，請檢查各輪狀態" : @"已完成兩輪比較";
  [self score];
}
- (void)textDidChange:(NSNotification *)note {
  [self score];
}
- (void)score {
  if (_results.count != 2)
    return;
  NSData *ref = [_reference.string dataUsingEncoding:NSUTF8StringEncoding];
  for (int i = 0; i < 2; i++) {
    if ([_results[i][@"Issue"] length])
      continue;
    NSData *text = [_texts[i].string dataUsingEncoding:NSUTF8StringEncoding];
    char *result = goComparisonScore((char *)ref.bytes, (int)ref.length,
                                     (char *)text.bytes, (int)text.length);
    NSString *s = [NSString stringWithUTF8String:result];
    free(result);
    _scores[i].stringValue = [@"字元錯誤率 · " stringByAppendingString:s];
  }
}
- (void)windowWillClose:(NSNotification *)notification {
  [self cancel:nil];
  _generation = 0;
  _row = 0;
  _reference.string = @"";
  _status.stringValue = @"";
  [self clearResults];
}
@end
