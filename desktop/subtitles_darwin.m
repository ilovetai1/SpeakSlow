#import "subtitles_darwin.h"
#import "_cgo_export.h"

@implementation SSSubtitleWindow {
  NSTextField *_source, *_destination, *_status;
  NSTextView *_preview;
  NSButton *_choose, *_start, *_cancel, *_save, *_chooseOutput;
  NSString *_previewSource, *_suggested;
  long long _generation;
  BOOL _working;
}
- (instancetype)init {
  NSWindow *w = [[NSWindow alloc]
      initWithContentRect:NSMakeRect(0, 0, 660, 450)
                styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
                  backing:NSBackingStoreBuffered
                    defer:NO];
  self = [super initWithWindow:w];
  if (!self)
    return nil;
  w.title = @"SpeakSlow 3 · 字幕匯出";
  w.releasedWhenClosed = NO;
  w.delegate = self;
  [w center];
  _source = [self field:@"來源媒體" y:398];
  _source.delegate = self;
  _choose = [self button:@"選擇媒體…"
                   frame:NSMakeRect(544, 394, 108, 32)
                  action:@selector(pickSource:)];
  _start = [self button:@"產生字幕"
                  frame:NSMakeRect(15, 353, 110, 34)
                 action:@selector(start:)];
  _cancel = [self button:@"取消辨識"
                   frame:NSMakeRect(125, 353, 110, 34)
                  action:@selector(cancel:)];
  _status = [NSTextField wrappingLabelWithString:@"使用 Apple 語音分段時間碼"];
  _status.frame = NSMakeRect(239, 350, 405, 38);
  [_status setAccessibilityLabel:@"字幕狀態"];
  [w.contentView addSubview:_status];
  NSScrollView *scroll = [NSTextView scrollableTextView];
  scroll.borderType = NSBezelBorder;
  scroll.frame = NSMakeRect(16, 102, 628, 240);
  _preview = (NSTextView *)scroll.documentView;
  _preview.editable = NO;
  _preview.richText = NO;
  _preview.textContainerInset = NSMakeSize(7, 7);
  [_preview setAccessibilityLabel:@"字幕預覽"];
  [w.contentView addSubview:scroll];
  _destination = [self field:@"字幕目的地" y:62];
  _chooseOutput = [self button:@"選擇資料夾…"
                         frame:NSMakeRect(544, 58, 108, 32)
                        action:@selector(pickOutput:)];
  _save = [self button:@"儲存 SRT"
                 frame:NSMakeRect(529, 14, 119, 35)
                action:@selector(save:)];
  [self update];
  return self;
}
- (NSButton *)button:(NSString *)title frame:(NSRect)frame action:(SEL)sel {
  NSButton *b = [NSButton buttonWithTitle:title target:self action:sel];
  b.frame = frame;
  [self.window.contentView addSubview:b];
  return b;
}
- (NSTextField *)field:(NSString *)label y:(CGFloat)y {
  NSTextField *l = [NSTextField labelWithString:label];
  l.frame = NSMakeRect(16, y, 88, 25);
  [self.window.contentView addSubview:l];
  NSTextField *f = [NSTextField textFieldWithString:@""];
  f.frame = NSMakeRect(108, y, 434, 26);
  [f setAccessibilityLabel:label];
  [self.window.contentView addSubview:f];
  return f;
}
- (void)update {
  _source.enabled = _choose.enabled = _start.enabled = !_working;
  _cancel.enabled = _working;
  _save.enabled = _chooseOutput.enabled =
      !_working && _preview.string.length > 0;
}
- (void)show {
  [self.window makeKeyAndOrderFront:nil];
}
- (void)discard {
  if (_generation)
    goDiscardSubtitle(_generation);
  _generation = 0;
  _working = NO;
  _previewSource = nil;
  _preview.string = @"";
  [self update];
}
- (void)sourceChanged {
  if (_previewSource && ![_previewSource isEqual:_source.stringValue]) {
    [self discard];
    _status.stringValue = @"來源已變更，請重新產生字幕";
  }
}
- (void)controlTextDidChange:(NSNotification *)note {
  if (note.object == _source)
    [self sourceChanged];
}
- (void)pickSource:(id)sender {
  NSOpenPanel *p = [NSOpenPanel openPanel];
  p.canChooseDirectories = NO;
  [p beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse r) {
              if (r == NSModalResponseOK) {
                self->_source.stringValue = p.URL.path;
                [self sourceChanged];
              }
            }];
}
- (void)start:(id)sender {
  if (_working)
    return;
  NSString *path = _source.stringValue;
  if (!path.isAbsolutePath) {
    _status.stringValue = @"請選擇來源媒體或輸入完整路徑";
    return;
  }
  [self sourceChanged];
  long long generation = goBeginSubtitle((char *)path.fileSystemRepresentation);
  if (!generation) {
    _status.stringValue = @"目前有其他工作進行中";
    return;
  }
  _generation = generation;
  _preview.string = @"";
  _working = YES;
  _previewSource = [path copy];
  NSString *newPath = [[path stringByDeletingPathExtension]
      stringByAppendingPathExtension:@"srt"];
  if (!_destination.stringValue.length ||
      [_destination.stringValue isEqual:_suggested])
    _destination.stringValue = newPath;
  _suggested = newPath;
  _status.stringValue = @"正在辨識字幕";
  [self update];
}
- (void)finished:(long long)generation message:(NSString *)message {
  if (_generation != generation)
    return;
  int count = 0;
  char *s = goSubtitleText(generation, &count);
  if (s) {
    _preview.string = [NSString stringWithUTF8String:s];
    free(s);
    _status.stringValue =
        [NSString stringWithFormat:@"字幕已就緒，共 %d 段", count];
  } else {
    _generation = 0;
    _preview.string = @"";
    _status.stringValue = message;
  }
  _working = NO;
  [self update];
}
- (void)cancel:(id)sender {
  if (!_working)
    return;
  goCancelSubtitle(_generation);
  _cancel.enabled = NO;
  _status.stringValue = @"正在取消字幕辨識";
}
- (void)save:(id)sender {
  [self sourceChanged];
  if (!_generation || !_preview.string.length)
    return;
  NSString *path = _destination.stringValue;
  long long generation = _generation;
  char *err =
      goSaveSubtitle(generation, (char *)path.fileSystemRepresentation, 0);
  if (!err) {
    _status.stringValue = @"字幕已儲存";
    return;
  }
  NSString *issue = [NSString stringWithUTF8String:err];
  free(err);
  if (![issue isEqual:@"confirm_replace"]) {
    _status.stringValue = issue;
    return;
  }
  NSAlert *a = [NSAlert new];
  a.messageText = @"取代既有字幕檔？";
  a.informativeText = path;
  [a addButtonWithTitle:@"取消"];
  [a addButtonWithTitle:@"取代"];
  [a beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse response) {
              if (response != NSAlertSecondButtonReturn ||
                  self->_generation != generation)
                return;
              char *error = goSaveSubtitle(
                  generation, (char *)path.fileSystemRepresentation, 1);
              self->_status.stringValue =
                  error ? [NSString stringWithUTF8String:error] : @"字幕已儲存";
              free(error);
            }];
}
- (void)pickOutput:(id)sender {
  NSOpenPanel *p = [NSOpenPanel openPanel];
  p.canChooseFiles = NO;
  p.canChooseDirectories = YES;
  [p beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse r) {
              if (r != NSModalResponseOK)
                return;
              NSString *name = self->_destination.stringValue.lastPathComponent;
              self->_destination.stringValue = [p.URL.path
                  stringByAppendingPathComponent:name.length
                                                     ? name
                                                     : self->_suggested
                                                           .lastPathComponent];
            }];
}
- (void)windowWillClose:(NSNotification *)note {
  [self discard];
  _source.stringValue = @"";
  _destination.stringValue = @"";
  _suggested = nil;
  _status.stringValue = @"使用 Apple 語音分段時間碼";
}
@end
