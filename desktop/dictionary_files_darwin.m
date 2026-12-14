#import "dictionary_files_darwin.h"
#import "_cgo_export.h"
#import <UniformTypeIdentifiers/UniformTypeIdentifiers.h>

@implementation SSDictionaryFiles {
  NSTextField *_source, *_destination, *_status;
  NSButton *_merge, *_replace, *_exportFile, *_pickSource, *_pickTarget,
      *_cancel;
  NSString *_confirmation, *_token, *_reviewedPath, *_runningPath;
  BOOL _exporting;
  BOOL _busy;
}
- (NSButton *)button:(NSString *)title
                   x:(CGFloat)x
                   y:(CGFloat)y
               width:(CGFloat)w
              action:(SEL)action {
  NSButton *b = [NSButton buttonWithTitle:title target:self action:action];
  b.frame = NSMakeRect(x, y, w, 32);
  [self addSubview:b];
  return b;
}
- (NSTextField *)label:(NSString *)text y:(CGFloat)y {
  NSTextField *f = [NSTextField wrappingLabelWithString:text];
  f.frame = NSMakeRect(16, y, 500, 34);
  [self addSubview:f];
  return f;
}
- (NSTextField *)pathField:(NSString *)label y:(CGFloat)y {
  NSTextField *f = [NSTextField textFieldWithString:@""];
  [f setAccessibilityLabel:label];
  f.delegate = self;
  f.placeholderString = @"JSON 或 CSV 檔案的完整路徑";
  f.frame = NSMakeRect(16, y, 378, 26);
  [self addSubview:f];
  return f;
}
- (instancetype)initWithFrame:(NSRect)frame {
  self = [super initWithFrame:frame];
  if (!self)
    return nil;
  [self label:@"匯入字典：合併時略過既有全域詞；取代只影響全域。App "
              @"詞條依來源保留範圍。"
            y:318];
  _source = [self pathField:@"匯入字典來源" y:287];
  _pickSource = [self button:@"選擇來源…"
                           x:398
                           y:283
                       width:116
                      action:@selector(pickSource:)];
  _merge = [self button:@"合併詞條"
                      x:14
                      y:246
                  width:120
                 action:@selector(run:)];
  _replace = [self button:@"取代全域詞條"
                        x:140
                        y:246
                    width:166
                   action:@selector(run:)];
  [self label:@"匯出字典：JSON 包含全域和 App 詞條；CSV 只含全域。" y:186];
  _destination = [self pathField:@"匯出字典目的" y:155];
  _pickTarget = [self button:@"選擇目的…"
                           x:398
                           y:151
                       width:116
                      action:@selector(pickTarget:)];
  _exportFile = [self button:@"匯出字典"
                           x:14
                           y:114
                       width:145
                      action:@selector(run:)];
  _cancel = [self button:@"取消"
                       x:390
                       y:114
                   width:124
                  action:@selector(cancel:)];
  _status = [self label:@"" y:24];
  _status.frame = NSMakeRect(16, 16, 498, 83);
  [_status setAccessibilityLabel:@"字典檔案狀態"];
  [self resetConfirmation];
  return self;
}
- (void)resetConfirmation {
  _confirmation = _token = _reviewedPath = nil;
  _replace.title = @"取代全域詞條";
  _exportFile.title = @"匯出字典";
  _cancel.enabled = _busy;
}
- (void)resetReview {
  if (!_confirmation)
    return;
  [self resetConfirmation];
  _status.stringValue = @"請重新核對字典檔案操作";
}
- (void)controlTextDidChange:(NSNotification *)notification {
  [self resetReview];
}
- (void)setBusy:(BOOL)busy {
  _busy = busy;
  _source.enabled = _destination.enabled = _merge.enabled = _replace.enabled =
      _exportFile.enabled = _pickTarget.enabled = _pickSource.enabled = !busy;
  _cancel.enabled = busy || _confirmation != nil;
}
- (void)pickSource:(id)sender {
  NSOpenPanel *p = [NSOpenPanel openPanel];
  p.allowedContentTypes = @[ UTTypeJSON, UTTypeCommaSeparatedText ];
  p.canChooseDirectories = NO;
  [p beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse a) {
              if (a == NSModalResponseOK) {
                [self resetConfirmation];
                self->_source.stringValue = p.URL.path;
              }
            }];
}
- (void)pickTarget:(id)sender {
  NSSavePanel *p = [NSSavePanel savePanel];
  p.allowedContentTypes = @[ UTTypeJSON, UTTypeCommaSeparatedText ];
  p.nameFieldStringValue = _destination.stringValue.lastPathComponent.length
                               ? _destination.stringValue.lastPathComponent
                               : @"SpeakSlow-字典.json";
  [p beginSheetModalForWindow:self.window
            completionHandler:^(NSModalResponse a) {
              if (a == NSModalResponseOK) {
                [self resetConfirmation];
                self->_destination.stringValue = p.URL.path;
              }
            }];
}
- (void)cancel:(id)sender {
  if (_busy) {
    goCancelDictionaryFile();
    return;
  }
  [self resetConfirmation];
  _status.stringValue = @"已取消確認";
}
- (void)run:(NSButton *)sender {
  if (_busy)
    return;
  BOOL exporting = sender == _exportFile;
  NSString *path = exporting ? _destination.stringValue : _source.stringValue;
  NSString *action = exporting          ? @"export"
                     : sender == _merge ? @"merge"
                                        : @"replace";
  NSString *token = @"";
  if ([_confirmation isEqual:action] && [_reviewedPath isEqual:path]) {
    action = exporting ? @"confirmExport" : @"confirmReplace";
    token = _token;
  }
  [self resetConfirmation];
  if (!path.isAbsolutePath) {
    _status.stringValue = @"請提供 JSON 或 CSV 檔案的完整路徑";
    return;
  }
  [self setBusy:YES];
  _status.stringValue = @"正在處理字典檔案";
  _exporting = exporting;
  _runningPath = path.copy;
  void *owner = (void *)CFBridgingRetain(self);
  if (!goBeginDictionaryFile((char *)action.UTF8String,
                             (char *)path.fileSystemRepresentation,
                             (char *)token.UTF8String, owner)) {
    CFRelease(owner);
    [self setBusy:NO];
    _status.stringValue = @"目前無法開始字典檔案操作";
  }
}
- (void)finished:(NSDictionary *)r {
  BOOL exporting = _exporting;
  NSString *path = _runningPath;
  _runningPath = nil;
  [self setBusy:NO];
  if (!r || r[@"Issue"]) {
    self->_status.stringValue = r[@"Issue"] ?: @"無法讀取工作結果";
    return;
  }
  if ([r[@"Confirm"] length]) {
    self->_confirmation = r[@"Confirm"];
    self->_token = r[@"Token"];
    self->_reviewedPath = path;
    self->_cancel.enabled = YES;
    if (exporting) {
      self->_exportFile.title = @"確認覆寫檔案";
      self->_status.stringValue = @"目的檔案已存在，確認後將覆寫選取的檔案。";
    } else {
      self->_replace.title = @"確認取代全域";
      self->_status.stringValue = [NSString
          stringWithFormat:
              @"將移除 %@ 筆全域詞條，匯入 %@ 筆全域及 %@ 筆 App 詞條。",
              r[@"Removed"], r[@"Global"], r[@"Scoped"]];
    }
  } else if (exporting) {
    self->_status.stringValue = [NSString
        stringWithFormat:
            @"已匯出 %@ 筆全域、%@ 筆 App 詞條；略過 %@ 筆 App 詞條。",
            r[@"Global"], r[@"Scoped"], r[@"Excluded"]];
  } else {
    self->_status.stringValue = [NSString
        stringWithFormat:
            @"已匯入 %@ 筆全域、%@ 筆 App 詞條；略過 %@ 筆重複全域詞。",
            r[@"Global"], r[@"Scoped"], r[@"Skipped"]];
  }
}
@end
void SSDictionaryFileFinished(void *owner, char *data) {
  @autoreleasepool {
    SSDictionaryFiles *view = CFBridgingRelease(owner);
    NSDictionary *report =
        data ? [NSJSONSerialization
                   JSONObjectWithData:[NSData dataWithBytes:data
                                                     length:strlen(data)]
                              options:0
                                error:nil]
             : nil;
    dispatch_async(dispatch_get_main_queue(), ^{
      [view finished:report];
    });
  }
}
