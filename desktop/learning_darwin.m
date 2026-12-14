#import "learning_darwin.h"
#import "observation_darwin.h"
#import "_cgo_export.h"

@implementation SSCorrectionReview {
  NSTableView *_table;
  NSArray<NSDictionary *> *_rows;
  NSTextField *_status, *_excluded;
  NSButton *_observe;
  NSButton *_global, *_approve, *_dismiss, *_undo;
}
- (NSButton *)button:(NSString *)title frame:(NSRect)frame action:(SEL)action {
  NSButton *button = [NSButton buttonWithTitle:title target:self action:action];
  button.frame = frame;
  [self addSubview:button];
  return button;
}
- (instancetype)initWithFrame:(NSRect)frame {
  self = [super initWithFrame:frame];
  if (!self) return nil;
  _observe = [NSButton checkboxWithTitle:@"貼字後觀察改詞（最多 15 秒）" target:self action:@selector(toggleObservation:)];
  _observe.frame = NSMakeRect(14, 335, 300, 27);
  [self addSubview:_observe];
  NSTextField *excludedLabel = [NSTextField labelWithString:@"排除 App"];
  excludedLabel.frame = NSMakeRect(16, 307, 65, 24);
  [self addSubview:excludedLabel];
  _excluded = [NSTextField textFieldWithString:@""];
  _excluded.frame = NSMakeRect(85, 305, 290, 26);
  _excluded.placeholderString = @"以逗號分隔 App 的 bundle ID";
  _excluded.toolTip = @"排除的 App 也會使用通用字典與一般自動寫作格式。";
  [_excluded setAccessibilityLabel:@"排除 App 清單"];
  [self addSubview:_excluded];
  [self button:@"儲存排除清單" frame:NSMakeRect(379, 303, 136, 30) action:@selector(saveObservation:)];
  NSTextField *hint = [NSTextField labelWithString:@"只將符合條件的一組改詞存入此 Mac，核准後才套用。"];
  hint.frame = NSMakeRect(16, 276, 500, 24);
  [self addSubview:hint];
  _table = [NSTableView new];
  _table.delegate = self;
  _table.dataSource = self;
  _table.usesAlternatingRowBackgroundColors = YES;
  NSArray *columns = @[@[@"Original", @"原詞", @90], @[@"Replacement", @"替換詞", @98],
                       @[@"Bundle", @"App 範圍", @196], @[@"State", @"狀態", @78]];
  for (NSArray *entry in columns) {
    NSTableColumn *c = [[NSTableColumn alloc] initWithIdentifier:entry[0]];
    c.title = entry[1];
    c.width = [entry[2] doubleValue];
    [_table addTableColumn:c];
  }
  NSScrollView *scroll = [[NSScrollView alloc] initWithFrame:NSMakeRect(14, 94, 500, 178)];
  scroll.hasVerticalScroller = YES;
  scroll.borderType = NSBezelBorder;
  scroll.documentView = _table;
  [self addSubview:scroll];
  _global = [NSButton checkboxWithTitle:@"套用至所有 App" target:nil action:nil];
  _global.frame = NSMakeRect(14, 54, 136, 30);
  [self addSubview:_global];
  _approve = [self button:@"核准" frame:NSMakeRect(150, 52, 66, 32) action:@selector(decide:)];
  _dismiss = [self button:@"忽略" frame:NSMakeRect(218, 52, 66, 32) action:@selector(decide:)];
  _undo = [self button:@"撤回核准" frame:NSMakeRect(286, 52, 93, 32) action:@selector(decide:)];
  [self button:@"重新整理" frame:NSMakeRect(416, 52, 96, 32) action:@selector(refresh:)];
  _status = [NSTextField wrappingLabelWithString:@""];
  [_status setAccessibilityLabel:@"改詞審核狀態"];
  _status.frame = NSMakeRect(16, 8, 495, 40);
  [self addSubview:_status];
  return self;
}
- (NSDictionary *)preferences {
  char *data = goObservationPreferences();
  NSDictionary *result = data ? [NSJSONSerialization JSONObjectWithData:
      [NSData dataWithBytes:data length:strlen(data)] options:0 error:nil] : nil;
  free(data);
  return result;
}
- (void)toggleObservation:(id)sender {
  if (_observe.state == NSControlStateValueOn) {
    [self saveObservation:sender];
    return;
  }
  SSStopCorrection();
  BOOL saved = goDisableObservation();
  [self refresh:nil];
  _status.stringValue = saved ? @"已停止改詞觀察" : @"本次已停止觀察；停用設定未寫入，下次啟動請再確認";
}
- (void)saveObservation:(id)sender {
  NSMutableArray *ids = [NSMutableArray array];
  for (NSString *item in [_excluded.stringValue componentsSeparatedByString:@","]) {
    NSString *value = [item stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
    if (value.length) [ids addObject:value];
  }
  NSData *list = [NSJSONSerialization dataWithJSONObject:ids options:0 error:nil];
  NSString *json = [[NSString alloc] initWithData:list encoding:NSUTF8StringEncoding];
  BOOL saved = json && goSaveObservationSettings(_observe.state == NSControlStateValueOn, (char *)json.UTF8String);
  SSStopCorrection();
  [self refresh:nil];
  _status.stringValue = saved ? @"已儲存觀察設定" : @"觀察設定未儲存，請檢查排除清單及儲存空間";
}
- (void)refresh:(id)sender {
  NSDictionary *prefs = [self preferences];
  _observe.state = [prefs[@"enabled"] boolValue];
  _excluded.stringValue = [prefs[@"excluded"] componentsJoinedByString:@", "] ?: @"";
  char *raw = goLearningRows();
  NSArray *rows = raw ? [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:raw length:strlen(raw)]
                                                         options:0 error:nil] : nil;
  free(raw);
  _rows = rows ?: @[];
  [_table deselectAll:nil];
  [_table reloadData];
  [self selectionChanged];
  _status.stringValue = !prefs ? @"觀察設定無法讀取，目前略過觀察" : !rows ? @"無法讀取改詞候選或撤回紀錄" :
                         rows.count ? @"選取一筆詞彙進行審核。" : @"目前沒有待核准或可撤回的詞彙。";
  if (prefs && rows) {
    NSDictionary *messages = @{@"added":@"已建立或更新待核准候選", @"failed":@"改詞候選未能儲存",
      @"policy_error":@"讀取改詞觀察設定失敗", @"off_unsaved":@"本次已停止觀察；停用設定未寫入，下次啟動請再確認", @"full":@"候選佇列已滿", @"unproven":@"無法確認本次輸入範圍",
      @"unavailable":@"目前欄位不支援改詞觀察", @"observing":@"正在觀察本次輸入的改詞",
      @"ineligible":@"本次修改不符合詞彙條件", @"expired":@"本次改詞觀察已結束"};
    NSString *message = messages[prefs[@"status"] ?: @""];
    if (message) _status.stringValue = message;
  }
}
- (NSDictionary *)selected {
  NSInteger row = _table.selectedRow;
  return row < 0 || row >= (NSInteger)_rows.count ? nil : _rows[row];
}
- (void)selectionChanged {
  NSDictionary *row = [self selected];
  BOOL pending = [row[@"State"] isEqual:@"pending"];
  _global.state = NSControlStateValueOff;
  _global.enabled = _approve.enabled = _dismiss.enabled = pending;
  _undo.enabled = [row[@"State"] isEqual:@"approved"];
}
- (void)tableViewSelectionDidChange:(NSNotification *)n { [self selectionChanged]; }
- (NSInteger)numberOfRowsInTableView:(NSTableView *)view { return _rows.count; }
- (NSView *)tableView:(NSTableView *)view viewForTableColumn:(NSTableColumn *)column row:(NSInteger)index {
  NSDictionary *row = _rows[index];
  NSTextField *label = [view makeViewWithIdentifier:column.identifier owner:self];
  if (!label) {
    label = [NSTextField labelWithString:@""];
    label.identifier = column.identifier;
    label.lineBreakMode = NSLineBreakByTruncatingTail;
  }
  NSString *value = row[column.identifier];
  if ([column.identifier isEqual:@"State"])
    value = [value isEqual:@"pending"] ? @"待核准" : @"已核准";
  if ([column.identifier isEqual:@"Bundle"] && !value.length)
    value = @"所有 App";
  label.stringValue = value;
  label.toolTip = value;
  return label;
}
- (void)decide:(NSButton *)sender {
  NSDictionary *row = [self selected];
  if (!row) return;
  NSString *action = sender == _undo ? @"undo" : sender == _dismiss ? @"dismiss" :
                     _global.state == NSControlStateValueOn ? @"global" : @"app";
  char *issue = goDecideLearning((char *)[row[@"ID"] UTF8String], (char *)[row[@"Token"] UTF8String],
                                 (char *)action.UTF8String);
  [self refresh:nil];
  if (issue) {
    _status.stringValue = [NSString stringWithUTF8String:issue];
    free(issue);
  } else {
    _status.stringValue = [action isEqual:@"undo"] ? @"已撤回核准" :
                          [action isEqual:@"dismiss"] ? @"已忽略候選" :
                          [action isEqual:@"global"] ? @"已加入全域字典" : @"已加入此 App 的字典";
  }
}
@end
