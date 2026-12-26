#import "output_darwin.h"
#import <Carbon/Carbon.h>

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
  NSTimeInterval deadline = NSProcessInfo.processInfo.systemUptime + 1.0;
  NSTimer *timer = [NSTimer timerWithTimeInterval:.03 repeats:YES block:^(NSTimer *t) {
    if (NSProcessInfo.processInfo.systemUptime > deadline || !stillStarting()) {
      [t invalidate];
      captured(nil);
      return;
    }
    id field = readFocus();
    if (field) {
      [t invalidate];
      captured(stillStarting() && NSProcessInfo.processInfo.systemUptime <= deadline ? field : nil);
    }
  }];
  [NSRunLoop.mainRunLoop addTimer:timer forMode:NSRunLoopCommonModes];
}

id SSFocusedEditorInWindow(id window, NSArray *(^attributes)(id), BOOL *unpublished) {
  if (unpublished) *unpublished = NO;
  if (!window) return nil;
  // Reject incomplete or ambiguous searches rather than guessing a target.
  NSMutableOrderedSet *nodes = [NSMutableOrderedSet orderedSetWithObject:window];
  id editor = nil;
  BOOL secure = NO;
  for (NSUInteger i = 0; i < nodes.count; i++) {
    id node = nodes[i];
    NSArray *values = attributes(node);
    if (values.count != 3) return nil;
    id role = values[0], focused = values[1], children = values[2];
    if (![role isKindOfClass:NSString.class]) return nil;
    if ([role isEqual:@"AXSecureTextField"]) secure = YES;
    if ([focused isEqual:@YES] && !SSFocusContainer(role) && !SSTextEditorRole(role)) return nil;
    if (SSTextEditorRole(role)) {
      if ([focused isEqual:@YES]) {
        if (editor) return nil;
        editor = node;
      }
      // An unfocused combo box can contain a focused text field.
      if (![role isEqual:@"AXComboBox"]) continue;
    }
    if ([children isKindOfClass:NSArray.class]) {
      // A long conversation can exceed 512 nodes. Keep the caller's AX
      // time budget and reject truncated searches, even after finding a match.
      if ([children count] > 4096 || nodes.count + [children count] > 4096)
        return nil;
      [nodes addObjectsFromArray:children];
    }
  }
  if (unpublished) *unpublished = !editor && !secure;
  return editor;
}

BOOL SSWebEditorApp(NSString *bundle) {
  return [bundle isEqual:@"com.openai.codex"] || [bundle isEqual:@"com.stablyai.orca"] ||
         [bundle isEqual:@"com.tinyspeck.slackmacgap"] || [bundle isEqual:@"com.spotify.client"] ||
         [bundle isEqual:@"company.thebrowser.Browser"] || [bundle isEqual:@"com.google.antigravity"] ||
         [bundle isEqual:@"app.zen-browser.zen"];
}

void SSRequestEditorTree(NSString *bundle, AXError (^request)(NSString *attribute)) {
  if (!SSWebEditorApp(bundle)) return;
  // Gecko exposes only AXWindow until the enhanced-UI request. Codex
  // and Spotify can reject the Electron hint. AX setter results alone
  // never establish that the editor exists or received text.
  if ([bundle isEqual:@"app.zen-browser.zen"]) {
    request(@"AXEnhancedUserInterface");
    return;
  }
  AXError result = request(@"AXManualAccessibility");
  if (result == kAXErrorAttributeUnsupported || result == kAXErrorNotImplemented)
    request(@"AXEnhancedUserInterface");
}

BOOL SSFocusContainer(NSString *role) {
  return [role isEqual:@"AXWindow"] || [role isEqual:@"AXWebArea"] ||
         [role isEqual:@"AXGroup"];
}

BOOL SSTextEditorRole(NSString *role) {
  return [role isEqual:@"AXTextField"] || [role isEqual:@"AXTextArea"] ||
         [role isEqual:@"AXComboBox"];
}

// Wait before taking clipboard ownership. A key that stays held cancels this
// attempt. Never schedule another write after a paste has been dispatched.
void SSWaitForModifiers(BOOL (^held)(void), SSOutputCheck validate, SSOutputDone done) {
  if (!held()) {
    done(validate());
    return;
  }
  NSTimeInterval deadline = NSProcessInfo.processInfo.systemUptime + .75;
  NSTimer *timer = [NSTimer timerWithTimeInterval:.015 repeats:YES block:^(NSTimer *t) {
    BOOL pressed = held();
    if (pressed && NSProcessInfo.processInfo.systemUptime < deadline) return;
    [t invalidate];
    done(pressed ? @"請放開修飾鍵後重新貼上" : validate());
  }];
  [NSRunLoop.mainRunLoop addTimer:timer forMode:NSRunLoopCommonModes];
}

// Some receivers track flagsChanged separately from the V key's own flags.
// Allocate the entire chord first so failure cannot leave Command pressed.
BOOL SSPostPaste(void (^post)(CGEventRef event)) {
  CGEventRef events[] = {
    CGEventCreateKeyboardEvent(NULL, kVK_Command, true),
    CGEventCreateKeyboardEvent(NULL, kVK_ANSI_V, true),
    CGEventCreateKeyboardEvent(NULL, kVK_ANSI_V, false),
    CGEventCreateKeyboardEvent(NULL, kVK_Command, false)
  };
  BOOL ready = events[0] && events[1] && events[2] && events[3];
  for (int i = 0; i < 4; i++) {
    if (ready) {
      CGEventSetFlags(events[i], i == 3 ? 0 : kCGEventFlagMaskCommand);
      post(events[i]);
    }
    if (events[i]) CFRelease(events[i]);
  }
  return ready;
}

// A proven empty Zen address bar has only one possible insertion point.
// The receiver must still return the exact text range and final caret.
NSRange SSComboSelection(NSRange selection, NSString *bundle, NSNumber *characterCount) {
  if (selection.location == NSNotFound && [bundle isEqual:@"app.zen-browser.zen"] &&
      [characterCount isEqual:@0])
    return NSMakeRange(0, 0);
  return selection;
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

// Poll the receipt, never the write. The delayed checks allow asynchronous
// editors time to consume Cmd+V inside the 750 ms clipboard ownership window.
static void checkReceipt(SSReceiptCheck read, BOOL clipboard, BOOL wantsReturn,
                         SSOutputDone done, int attempt) {
  NSString *issue = nil;
  SSReceipt receipt = read(&issue);
  if (issue || receipt == SSReceiptConfirmed) {
    done(issue);
    return;
  }
  if (receipt == SSReceiptPending && attempt < (clipboard ? 3 : 2)) {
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

BOOL SSDeliveryFocusMatches(NSUInteger start, NSUInteger delivery, NSUInteger current,
                            BOOL fieldKnown, BOOL windowKnown, BOOL identityMatches) {
  // A switch during delivery invalidates this entire attempt. An earlier
  // switch is harmless only when both original field AND window are known.
  return identityMatches && current == delivery &&
         (start == delivery || (fieldKnown && windowKnown));
}
