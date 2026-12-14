#import "ollama_darwin.h"
#import "_cgo_export.h"

@implementation SSOllamaView {
  NSTableView *_table;
  NSTextField *_current, *_status;
  NSButton *_refresh, *_use, *_enable, *_disable;
  NSArray<NSDictionary *> *_models;
  NSDictionary *_prefs;
  BOOL _busy;
}
- (NSButton *)button:(NSString *)title
                   x:(CGFloat)x
               width:(CGFloat)width
              action:(SEL)sel {
  NSButton *b = [NSButton buttonWithTitle:title target:self action:sel];
  b.frame = NSMakeRect(x, 69, width, 32);
  [self addSubview:b];
  return b;
}
- (instancetype)initWithFrame:(NSRect)frame {
  self = [super initWithFrame:frame];
  if (!self)
    return nil;
  _current = [NSTextField wrappingLabelWithString:@""];
  _current.frame = NSMakeRect(16, 315, 500, 42);
  [_current setAccessibilityLabel:@"本機潤稿設定"];
  [self addSubview:_current];
  _table = [NSTableView new];
  _table.delegate = self;
  _table.dataSource = self;
  _table.usesAlternatingRowBackgroundColors = YES;
  for (NSArray *v in @[
         @[ @"name", @"已安裝模型", @205 ], @[ @"size", @"大小", @77 ],
         @[ @"parameter_size", @"參數", @68 ],
         @[ @"quantization_level", @"量化", @80 ]
       ]) {
    NSTableColumn *col = [[NSTableColumn alloc] initWithIdentifier:v[0]];
    col.title = v[1];
    col.width = [v[2] doubleValue];
    [_table addTableColumn:col];
  }
  NSScrollView *scroll =
      [[NSScrollView alloc] initWithFrame:NSMakeRect(16, 110, 500, 195)];
  scroll.hasVerticalScroller = YES;
  scroll.borderType = NSBezelBorder;
  scroll.documentView = _table;
  [self addSubview:scroll];
  _refresh = [self button:@"重新整理模型"
                        x:12
                    width:126
                   action:@selector(refresh:)];
  _use = [self button:@"使用此模型" x:140 width:109 action:@selector(use:)];
  _enable = [self button:@"啟用自動潤稿"
                       x:250
                   width:128
                  action:@selector(enable:)];
  _disable = [self button:@"停用並釋放"
                        x:379
                    width:132
                   action:@selector(disable:)];
  _status = [NSTextField
      wrappingLabelWithString:@"按「重新整理模型」查詢本機已安裝的文字模型。"];
  _status.frame = NSMakeRect(16, 10, 497, 52);
  [_status setAccessibilityLabel:@"本機模型狀態"];
  [self addSubview:_status];
  return self;
}
- (NSDictionary *)selected {
  NSInteger row = _table.selectedRow;
  return row >= 0 && row < (NSInteger)_models.count ? _models[row] : nil;
}
- (void)buttons {
  BOOL has = [self selected] != nil;
  _refresh.enabled = !_busy;
  _use.enabled = _enable.enabled = !_busy && has;
  _disable.enabled = YES;
}
- (void)readSettings {
  char *data = goOllamaPreferences();
  _prefs = data ? [NSJSONSerialization
                      JSONObjectWithData:[NSData dataWithBytes:data
                                                        length:strlen(data)]
                                 options:0
                                   error:nil]
                : nil;
  free(data);
  if (!_prefs) {
    _current.stringValue = @"無法讀取本機潤稿設定";
  } else if ([_prefs[@"Active"] boolValue]) {
    _current.stringValue = [NSString
        stringWithFormat:@"目前模型：%@　自動潤稿：%@",
                         [_prefs[@"Model"] length] ? _prefs[@"Model"]
                                                   : @"未選擇",
                         [_prefs[@"Enabled"] boolValue] ? @"開啟" : @"關閉"];
  } else {
    _current.stringValue = @"目前使用其他潤稿服務";
  }
  [self buttons];
}
- (NSInteger)numberOfRowsInTableView:(NSTableView *)view {
  return _models.count;
}
- (NSView *)tableView:(NSTableView *)view
    viewForTableColumn:(NSTableColumn *)col
                   row:(NSInteger)index {
  NSDictionary *m = _models[index];
  NSTextField *f = [view makeViewWithIdentifier:col.identifier owner:self];
  if (!f) {
    f = [NSTextField labelWithString:@""];
    f.identifier = col.identifier;
    f.lineBreakMode = NSLineBreakByTruncatingTail;
  }
  if ([col.identifier isEqual:@"name"])
    f.stringValue = m[@"name"];
  else if ([col.identifier isEqual:@"size"])
    f.stringValue = [NSByteCountFormatter
        stringFromByteCount:[m[@"size"] longLongValue]
                 countStyle:NSByteCountFormatterCountStyleFile];
  else
    f.stringValue = m[@"details"][col.identifier] ?: @"";
  f.toolTip = f.stringValue;
  return f;
}
- (void)tableViewSelectionDidChange:(NSNotification *)note {
  [self buttons];
  if ([[self selected][@"size"] longLongValue] > 2000000000)
    _status.stringValue = @"此模型超過 2 GB，載入需要較多記憶體。";
}
- (void)begin:(NSString *)op model:(NSString *)model {
  if (!goBeginOllamaAction((char *)op.UTF8String,
                           (char *)(model ?: @"").UTF8String)) {
    _status.stringValue = @"本機模型工作進行中";
    return;
  }
  _busy = YES;
  [self buttons];
  _status.stringValue =
      [op isEqual:@"disable"] ? @"正在釋放本機資源" : @"正在檢查本機模型";
}
- (void)refresh:(id)sender {
  [self begin:@"refresh" model:nil];
}
- (void)use:(id)sender {
  [self begin:@"use" model:[self selected][@"name"]];
}
- (void)enable:(id)sender {
  [self begin:@"enable" model:[self selected][@"name"]];
}
- (void)disable:(id)sender {
  [self begin:@"disable" model:nil];
}
- (void)finished:(NSDictionary *)r {
  _busy = NO;
  [self readSettings];
  _status.stringValue = r[@"Message"] ?: @"無法讀取本機模型結果";
  if ([r[@"Action"] isEqual:@"refresh"]) {
    _models = [r[@"Models"] isKindOfClass:NSArray.class] ? r[@"Models"] : @[];
    [_table deselectAll:nil];
    [_table reloadData];
    NSString *saved = _prefs[@"Model"];
    NSString *preferred = saved.length ? saved : @"qwen3:1.7b";
    NSUInteger row = [[_models valueForKey:@"name"] indexOfObject:preferred];
    if (row == NSNotFound && saved.length && ![saved containsString:@":"])
      row = [[_models valueForKey:@"name"]
          indexOfObject:[saved stringByAppendingString:@":latest"]];
    if (row != NSNotFound)
      [_table selectRowIndexes:[NSIndexSet indexSetWithIndex:row]
          byExtendingSelection:NO];
    else if (saved.length && [r[@"OK"] boolValue])
      _status.stringValue =
          @"原選取模型目前不可用，請重新選取本機已安裝的文字模型";
  }
  [self buttons];
}
@end
