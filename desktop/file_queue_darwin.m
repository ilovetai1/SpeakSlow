#import "file_queue_darwin.h"
#import "_cgo_export.h"

@implementation SSFileQueueWindow {
  NSTableView *_table;
}
- (instancetype)init {
  NSWindow *window = [[NSWindow alloc]
      initWithContentRect:NSMakeRect(0, 0, 610, 280)
                styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskResizable
                  backing:NSBackingStoreBuffered defer:NO];
  self = [super initWithWindow:window];
  if (!self)
    return nil;
  window.title = @"SpeakSlow 3 · 音檔處理結果";
  window.releasedWhenClosed = NO;
  window.minSize = NSMakeSize(430, 160);
  NSScrollView *scroll = [[NSScrollView alloc] initWithFrame:window.contentView.bounds];
  scroll.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  scroll.hasVerticalScroller = YES;
  _table = [NSTableView new];
  _table.delegate = self;
  _table.dataSource = self;
  _table.usesAlternatingRowBackgroundColors = YES;
  for (NSString *name in @[@"音檔", @"處理狀態"]) {
    NSTableColumn *column = [[NSTableColumn alloc] initWithIdentifier:name];
    column.title = name;
    column.width = [name isEqualToString:@"音檔"] ? 230 : 360;
    [_table addTableColumn:column];
  }
  _table.columnAutoresizingStyle = NSTableViewLastColumnOnlyAutoresizingStyle;
  scroll.documentView = _table;
  [window.contentView addSubview:scroll];
  [window center];
  return self;
}
- (NSInteger)numberOfRowsInTableView:(NSTableView *)table {
  return goFileCount();
}
- (NSView *)tableView:(NSTableView *)table viewForTableColumn:(NSTableColumn *)column row:(NSInteger)row {
  NSTextField *label = [table makeViewWithIdentifier:column.identifier owner:self];
  if (!label) {
    label = [NSTextField labelWithString:@""];
    label.identifier = column.identifier;
    label.lineBreakMode = NSLineBreakByTruncatingMiddle;
  }
  char *value = goFileCell(row, [column.identifier isEqualToString:@"音檔"]);
  label.stringValue = [NSString stringWithUTF8String:value] ?: @"";
  free(value);
  label.toolTip = label.stringValue;
  return label;
}
- (void)refresh {
  [_table reloadData];
}
@end
