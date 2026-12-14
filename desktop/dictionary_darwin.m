#import "dictionary_darwin.h"
#import "_cgo_export.h"

@implementation SSDictionaryEditor {
  NSTableView *_table;
  NSArray<NSDictionary *> *_rows;
  NSTextField *_from, *_to, *_category, *_status;
  NSSearchField *_search;
  NSButton *_global, *_apps, *_prev, *_next, *_add, *_enabled, *_save, *_remove;
  NSInteger _offset;
  BOOL _adding, _confirmDelete;
  NSString *_query;
}
- (NSButton *)button:(NSString *)name frame:(NSRect)frame action:(SEL)action {
  NSButton *b = [NSButton buttonWithTitle:name target:self action:action];
  b.frame = frame;
  [self addSubview:b];
  return b;
}
- (NSTextField *)field:(NSString *)name at:(CGFloat)y {
  NSTextField *label = [NSTextField labelWithString:name];
  label.frame = NSMakeRect(14,y,80,24);
  [self addSubview:label];
  NSTextField *field = [NSTextField textFieldWithString:@""];
  [field setAccessibilityLabel:name];
  field.frame = NSMakeRect(94,y,285,25);
  [self addSubview:field];
  return field;
}
- (instancetype)initWithFrame:(NSRect)frame {
  self = [super initWithFrame:frame];
  if (!self) return nil;
  _global = [NSButton radioButtonWithTitle:@"全域詞條" target:self action:@selector(scope:)];
  _apps = [NSButton radioButtonWithTitle:@"App 專用詞條" target:self action:@selector(scope:)];
  _global.frame = NSMakeRect(14,333,96,30);
  _apps.frame = NSMakeRect(110,333,141,30);
  [self addSubview:_global]; [self addSubview:_apps];
  _global.state = NSControlStateValueOn;
  _query = @"";
  _search = [NSSearchField new];
  _search.placeholderString = @"搜尋詞彙或範圍";
  [_search setAccessibilityLabel:@"搜尋字典"];
  _search.frame = NSMakeRect(259,334,178,26);
  _search.target = self; _search.action = @selector(search:);
  [self addSubview:_search];
  [self button:@"搜尋" frame:NSMakeRect(440,332,74,30) action:@selector(search:)];
  _table = [NSTableView new];
  _table.delegate = self; _table.dataSource = self;
  _table.usesAlternatingRowBackgroundColors = YES;
  for (NSArray *entry in @[@[@"Original",@"原詞",@110],@[@"Replacement",@"替換",@115],
                            @[@"scopeLabel",@"適用範圍",@175],@[@"Enabled",@"狀態",@64]]) {
    NSTableColumn *c = [[NSTableColumn alloc] initWithIdentifier:entry[0]];
    c.title = entry[1]; c.width = [entry[2] doubleValue];
    [_table addTableColumn:c];
  }
  NSScrollView *scroll = [[NSScrollView alloc] initWithFrame:NSMakeRect(14,188,500,139)];
  scroll.hasVerticalScroller = YES; scroll.borderType = NSBezelBorder; scroll.documentView = _table;
  [self addSubview:scroll];
  _prev = [self button:@"上一頁" frame:NSMakeRect(12,155,76,30) action:@selector(page:)];
  _next = [self button:@"下一頁" frame:NSMakeRect(89,155,76,30) action:@selector(page:)];
  _add = [self button:@"新增全域詞條" frame:NSMakeRect(378,155,135,30) action:@selector(newRule:)];
  _from = [self field:@"辨識詞" at:126]; _to = [self field:@"替換文字" at:96]; _category = [self field:@"分類" at:66];
  _enabled = [NSButton checkboxWithTitle:@"啟用詞條" target:nil action:nil];
  _enabled.frame = NSMakeRect(390,122,118,28); [self addSubview:_enabled];
  _save = [self button:@"儲存詞條" frame:NSMakeRect(385,91,127,31) action:@selector(save:)];
  _remove = [self button:@"刪除詞條" frame:NSMakeRect(385,60,127,31) action:@selector(remove:)];
  _status = [NSTextField wrappingLabelWithString:@""];
  [_status setAccessibilityLabel:@"字典狀態"]; _status.frame = NSMakeRect(16,8,495,44); [self addSubview:_status];
  return self;
}
- (BOOL)isGlobal { return _global.state == NSControlStateValueOn; }
- (NSDictionary *)selected {
  NSInteger i = _table.selectedRow;
  return i>=0 && i<(NSInteger)_rows.count ? _rows[i] : nil;
}
- (void)selection {
  NSDictionary *r = [self selected];
  _confirmDelete = NO; _remove.title = @"刪除詞條";
  _from.stringValue = r[@"Original"] ?: @"";
  _to.stringValue = r[@"Replacement"] ?: @"";
  _category.stringValue = r[@"Category"] ?: @"";
  _enabled.state = r ? [r[@"Enabled"] boolValue] : _adding;
  _from.enabled = _to.enabled = _enabled.enabled = _save.enabled = (r != nil || _adding);
  _category.enabled = _save.enabled && self.isGlobal;
  _remove.enabled = r != nil;
}
- (void)tableViewSelectionDidChange:(NSNotification *)note {
  _adding = NO; [self selection];
}
- (NSInteger)numberOfRowsInTableView:(NSTableView *)table { return _rows.count; }
- (NSView *)tableView:(NSTableView *)view viewForTableColumn:(NSTableColumn *)column row:(NSInteger)row {
  NSDictionary *r = _rows[row];
  NSTextField *f = [view makeViewWithIdentifier:column.identifier owner:self];
  if (!f) {f=[NSTextField labelWithString:@""]; f.identifier=column.identifier; f.lineBreakMode=NSLineBreakByTruncatingTail;}
  NSString *v;
  if ([column.identifier isEqual:@"Enabled"]) v = [r[@"Enabled"] boolValue] ? @"啟用" : @"停用";
  else if ([column.identifier isEqual:@"scopeLabel"]) v = [r[@"Scope"] isEqual:@"global"] ? @"所有 App" : r[@"Bundle"];
  else v = r[column.identifier];
  f.stringValue = v; f.toolTip = v;
  return f;
}
- (void)scope:(NSButton *)sender {
  _global.state = sender==_global; _apps.state = sender==_apps;
  _offset=0; [self refresh];
}
- (void)search:(id)sender { _query = _search.stringValue.copy; _offset=0; [self refresh]; }
- (void)page:(id)sender { _offset = MAX(0,_offset+(sender==_next ? 50 : -50)); [self refresh]; }
- (BOOL)refresh {
  char *p = goDictionaryPage(self.isGlobal ? 0 : 1,(char *)_query.UTF8String,_offset);
  NSDictionary *page = p ? [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:p length:strlen(p)] options:0 error:nil] : nil;
  free(p);
  _rows = page[@"Rows"] ?: @[]; _adding=NO;
  [_table deselectAll:nil]; [_table reloadData]; [self selection];
  _prev.enabled = _offset>0; _next.enabled = [page[@"More"] boolValue]; _add.enabled = page && self.isGlobal;
  _status.stringValue = !page ? @"無法讀取這個範圍的字典" : !_rows.count ? @"沒有符合的詞條" :
      [NSString stringWithFormat:@"第 %ld 至 %ld 筆", (long)_offset+1,(long)(_offset+_rows.count)];
  return page != nil;
}
- (void)newRule:(id)sender {
  [_table deselectAll:nil]; _adding=YES; [self selection];
  _status.stringValue=@"新增至全域字典";
  [self.window makeFirstResponder:_from];
}
- (void)submit:(NSString *)action {
  NSMutableDictionary *d = [[self selected] mutableCopy];
  if (!d && _adding && self.isGlobal) d = [@{@"Scope":@"global"} mutableCopy];
  if (!d) return;
  d[@"Original"] = _from.stringValue; d[@"Replacement"] = _to.stringValue;
  d[@"Category"] = _category.stringValue; d[@"Enabled"] = (_enabled.state==NSControlStateValueOn ? @YES : @NO);
  NSData *data = [NSJSONSerialization dataWithJSONObject:d options:0 error:nil];
  NSString *json = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
  if (!json) { _status.stringValue = @"詞條無法讀取"; return; }
  char *issue = goChangeDictionary((char *)action.UTF8String,(char *)json.UTF8String);
  _confirmDelete = NO; _remove.title = @"刪除詞條";
  if (issue) { _status.stringValue = [NSString stringWithUTF8String:issue]; free(issue); return; }
  if (![self refresh]) { _status.stringValue = @"字典已更新，但無法重新讀取"; return; }
  _status.stringValue = [action isEqual:@"delete"] ? @"已刪除詞條" : @"詞條已儲存";
}
- (void)save:(id)sender { [self submit:_adding ? @"add" : @"edit"]; }
- (void)remove:(id)sender {
  if (!_confirmDelete) {
    _confirmDelete = YES; _remove.title=@"確認刪除";
    _status.stringValue=@"再按一次確認刪除選取的詞條。";
    return;
  }
  [self submit:@"delete"];
}
@end
