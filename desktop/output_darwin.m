#import "output_darwin.h"

void SSDeliverDictation(NSInteger (^settings)(void), SSOutputCheck target,
                        void (^insert)(SSOutputCheck, SSOutputDone),
                        SSOutputCheck postReturn, SSOutputDone complete) {
  NSString *readFailure = @"無法讀取輸入設定，文字已保存在歷史";
  NSInteger flags = settings();
  if (flags < 0 || !(flags & SSOutputPaste)) {
    complete(flags < 0 ? readFailure : nil);
    return;
  }
  __block BOOL wantsReturn = (flags & SSOutputReturn) != 0;
  SSOutputCheck validate = ^NSString * {
    NSInteger current = settings();
    if (current < 0)
      return readFailure;
    if (!(current & SSOutputPaste))
      return @"自動輸入已停用，文字已保存在歷史";
    if (!(current & SSOutputReturn))
      wantsReturn = NO;
    return target();
  };
  NSString *issue = validate();
  if (issue) {
    complete(issue);
    return;
  }
  insert(validate, ^(NSString *insertIssue) {
    if (insertIssue || !wantsReturn) {
      complete(insertIssue);
      return;
    }
    // v2 gives the focused field 100 ms to process the insertion. Keep the
    // Go job alive until the optional Return is posted or explicitly skipped.
    NSTimer *timer = [NSTimer
        timerWithTimeInterval:.1
                      repeats:NO
                        block:^(NSTimer *unused) {
                          NSInteger current = settings();
                          if (current < 0) {
                            complete(@"無法讀取設定，已略過 Enter");
                            return;
                          }
                          if ((current & (SSOutputPaste | SSOutputReturn)) !=
                              (SSOutputPaste | SSOutputReturn)) {
                            complete(nil);
                            return;
                          }
                          NSString *error = target();
                          if (error) {
                            complete([@"已略過 Enter · "
                                stringByAppendingString:error]);
                            return;
                          }
                          complete(postReturn());
                        }];
    [NSRunLoop.mainRunLoop addTimer:timer forMode:NSRunLoopCommonModes];
    [NSRunLoop.mainRunLoop addTimer:timer forMode:NSModalPanelRunLoopMode];
  });
}

void SSRetryComposerFocus(BOOL (^stillStarting)(void), id (^readFocus)(void),
                          void (^captured)(id)) {
  NSTimeInterval deadline = NSProcessInfo.processInfo.systemUptime + .15;
  NSTimer *timer = [NSTimer timerWithTimeInterval:.03 repeats:YES block:^(NSTimer *t) {
    if (NSProcessInfo.processInfo.systemUptime > deadline || !stillStarting()) {
      [t invalidate];
      return;
    }
    id field = readFocus();
    if (field) {
      [t invalidate];
      if (stillStarting() && NSProcessInfo.processInfo.systemUptime <= deadline)
        captured(field);
    }
  }];
  [NSRunLoop.mainRunLoop addTimer:timer forMode:NSRunLoopCommonModes];
}

BOOL SSChatEditor(NSString *bundle) {
  return [bundle isEqualToString:@"com.stablyai.orca"] ||
         [bundle isEqualToString:@"com.tinyspeck.slackmacgap"];
}

BOOL SSElectronComposer(NSString *bundle) {
  return [bundle isEqualToString:@"com.openai.codex"] || SSChatEditor(bundle);
}

// Rich editors may acknowledge AXSelectedText without committing the edit.
// Prefer one normal Paste, then verify the receipt without repeating the write.
BOOL SSPreferNativeEditorPaste(NSString *bundle, NSString *role,
                              BOOL keyboardAllowed) {
  if (!keyboardAllowed) return NO;
  if ([role isEqualToString:@"AXTextField"])
    return SSChatEditor(bundle);
  return [role isEqualToString:@"AXTextArea"] &&
         ([bundle isEqualToString:@"com.apple.TextEdit"] || SSElectronComposer(bundle));
}

NSRange SSInsertedRange(NSRange selection, NSString *text) {
  if (selection.location >= (NSUInteger)NSIntegerMax || !text.length ||
      text.length > (NSUInteger)NSIntegerMax - selection.location)
    return NSMakeRange(NSNotFound, 0);
  return NSMakeRange(selection.location, text.length);
}
BOOL SSFieldReceivedText(NSRange inserted, NSRange selection,
                         NSString *expected, NSString *observed) {
  return inserted.location != NSNotFound &&
         inserted.length == expected.length && selection.length == 0 &&
         selection.location == NSMaxRange(inserted) &&
         [observed isEqualToString:expected];
}

// Poll the receipt, never the write. The two delayed checks allow asynchronous
// editors time to consume Cmd+V inside the 750 ms clipboard ownership window.
static void checkReceipt(SSReceiptCheck read, BOOL clipboard, BOOL wantsReturn,
                         SSOutputDone done, int attempt) {
  NSString *issue = nil;
  SSReceipt receipt = read(&issue);
  if (issue || receipt == SSReceiptConfirmed) {
    done(issue);
    return;
  }
  if (receipt == SSReceiptPending && attempt < 2) {
    NSTimer *timer = [NSTimer timerWithTimeInterval:attempt ? .22 : .10
                                           repeats:NO block:^(NSTimer *unused) {
      checkReceipt(read, clipboard, wantsReturn, done, attempt + 1);
    }];
    [NSRunLoop.mainRunLoop addTimer:timer forMode:NSRunLoopCommonModes];
    [NSRunLoop.mainRunLoop addTimer:timer forMode:NSModalPanelRunLoopMode];
    return;
  }
  NSString *reason = receipt == SSReceiptUnknown ? @"無法回讀原欄位"
      : clipboard ? @"未確認貼上" : @"未確認直接輸入";
  done([reason stringByAppendingString:wantsReturn
      ? @"，已略過 Enter，請檢查原欄位" : @"，請檢查原欄位 · 已存入歷史"]);
}

void SSAwaitReceipt(SSReceiptCheck read, BOOL clipboard, BOOL wantsReturn,
                    SSOutputDone done) {
  checkReceipt(read, clipboard, wantsReturn, done, 0);
}
