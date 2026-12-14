// Exercise the production delivery object with generated items on a named
// pasteboard. Never read, replace or observe the system general pasteboard.
#import "../desktop/output_darwin.h"
#import "../desktop/pasteboard_darwin.h"
#import <unistd.h>

typedef NSString * (^Check)(void);
typedef void (^Sent)(NSString *);
static NSString *const prefix = @"com.speakslow.acceptance.";
static NSString *const first = @"第一筆 Mac 輸入";
static NSString *const second = @"第二筆 App 輸入";
static void require(BOOL ok, const char *msg) {
  if (!ok) {
    fprintf(stderr, "%s\n", msg);
    exit(2);
  }
}
static void waitFor(BOOL (^ready)(void), NSTimeInterval seconds) {
  double end = NSProcessInfo.processInfo.systemUptime + seconds;
  while (!ready() && NSProcessInfo.processInfo.systemUptime < end)
    [[NSRunLoop currentRunLoop]
           runMode:NSDefaultRunLoopMode
        beforeDate:[NSDate dateWithTimeIntervalSinceNow:.02]];
  require(ready(), "timed out waiting for test condition");
}
static NSPasteboard *named(NSString *name) {
  require([name hasPrefix:prefix], "expected test-only board name");
  return [NSPasteboard pasteboardWithName:name];
}
static void clearBoard(NSPasteboard *p) {
  [p prepareForNewContentsWithOptions:NSPasteboardContentsCurrentHostOnly];
}
static void seed(NSPasteboard *p) {
  clearBoard(p);
  NSPasteboardItem *a = [NSPasteboardItem new], *b = [NSPasteboardItem new];
  [a setString:@"合成原稿" forType:NSPasteboardTypeString];
  NSData *rtf = [@"{\\rtf1\\ansi {\\b Synthetic} fixture}"
      dataUsingEncoding:NSASCIIStringEncoding];
  [a setData:rtf forType:NSPasteboardTypeRTF];
  const uint8_t bytes[] = {0, 10, 128, 255};
  [a setData:[NSData dataWithBytes:bytes length:sizeof(bytes)]
      forType:@"com.speakslow.fixture-bytes"];
  [b setString:@"其他項目" forType:NSPasteboardTypeString];
  require([p writeObjects:@[ a, b ]], "could not seed private board");
}
static NSArray *contents(NSPasteboard *p) {
  NSMutableArray *result = [NSMutableArray array];
  for (NSPasteboardItem *item in p.pasteboardItems) {
    NSMutableDictionary *values = [NSMutableDictionary dictionary];
    for (NSPasteboardType type in item.types) {
      NSData *d = [item dataForType:type];
      require(d != nil, "unreadable fixture");
      values[type] = d;
    }
    [result addObject:values];
  }
  return result;
}
static SSPasteboardDelivery *delivery(NSPasteboard *p) {
  return
      [[SSPasteboardDelivery alloc] initWithBoard:p
                                    restoreFailed:^{
                                      require(NO, "could not restore fixture");
                                    }];
}
static Check valid(void) {
  return ^NSString * {
    return nil;
  };
}
static Sent success(void) {
  return ^(NSString *e) {
    require(e == nil, "unexpected paste rejection");
  };
}
static NSTask *child(NSArray<NSString *> *args) {
  NSTask *task = [NSTask new];
  task.executableURL =
      [NSURL fileURLWithPath:NSProcessInfo.processInfo.arguments[0]];
  task.arguments = args;
  require([task launchAndReturnError:nil], "could not start test process");
  return task;
}
static void joinChild(NSTask *task) {
  waitFor(
      ^BOOL {
        return !task.running;
      },
      7);
  require(task.terminationStatus == 0, "test child failed");
}

// The external receiver exercises AppKit's normal text-view pasteboard reader.
// No keyboard events or AX actions are synthesized.
static void receive(NSPasteboard *p, NSString *expected) {
  usleep(100000);
  NSTextView *field =
      [[NSTextView alloc] initWithFrame:NSMakeRect(0, 0, 300, 80)];
  field.richText = NO;
  require([field readSelectionFromPasteboard:p type:NSPasteboardTypeString],
          "receiver rejected string");
  require([field.string isEqual:expected], "receiver read wrong paste");
}
static void consecutive(NSPasteboard *p) {
  seed(p);
  NSArray *original = contents(p);
  SSPasteboardDelivery *d = delivery(p);
  NSMutableArray<NSTask *> *children = [NSMutableArray array];
  for (NSNumber *n in @[ @1, @2 ]) {
    NSString *text = n.intValue == 1 ? first : second;
    [d sendText:text
          validate:valid()
              post:^NSString * {
                [children
                    addObject:child(@[ @"--receive", p.name, n.stringValue ])];
                return nil;
              }
        completion:success()];
  }
  require([d copyResult:@"explicit copy"] != nil, "overwrote pending paste");
  require(children.count == 1 && d.pending,
          "overlapping paste was not serialized");
  __block BOOL done = NO;
  [d whenSettled:^(BOOL ok) {
    require(ok, "settle failed");
    done = YES;
  }];
  waitFor(
      ^BOOL {
        return done;
      },
      5);
  require(!d.pending && children.count == 2,
          "idle reported before last restore");
  for (NSTask *t in children)
    joinChild(t);
  require([contents(p) isEqual:original], "multi-item snapshot mismatch");
}
static void interveningCopy(NSPasteboard *p) {
  seed(p);
  SSPasteboardDelivery *d = delivery(p);
  [d sendText:first validate:valid() post:valid() completion:success()];
  clearBoard(p);
  NSPasteboardItem *user = [NSPasteboardItem new];
  [user setString:first forType:NSPasteboardTypeString];
  [user setString:@"使用者另行複製" forType:@"com.speakslow.fixture-owner"];
  require([p writeObjects:@[ user ]], "could not replace fixture");
  NSArray *copy = contents(p);
  NSInteger change = p.changeCount;
  waitFor(
      ^BOOL {
        return !d.pending;
      },
      2);
  require(p.changeCount == change && [contents(p) isEqual:copy],
          "external same-text copy overwritten");
}
static void queuedCancellation(NSPasteboard *p) {
  seed(p);
  NSArray *original = contents(p);
  SSPasteboardDelivery *d = delivery(p);
  __block BOOL live = YES, rejected = NO;
  [d sendText:first validate:valid() post:valid() completion:success()];
  [d sendText:second
      validate:^NSString * {
        return live ? nil : @"cancelled";
      }
      post:^NSString * {
        require(NO, "late cancelled paste posted");
        return nil;
      }
      completion:^(NSString *e) {
        rejected = e != nil;
      }];
  live = NO;
  waitFor(
      ^BOOL {
        return !d.pending;
      },
      3);
  require(rejected && [contents(p) isEqual:original],
          "queued paste lost original");
}
static void rejectionAndEmpty(NSPasteboard *p) {
  SSPasteboardDelivery *d = delivery(p);
  for (NSNumber *oversize in @[ @NO, @YES ]) {
    clearBoard(p);
    NSPasteboardItem *item = [NSPasteboardItem new];
    [item
        setData:[NSMutableData
                    dataWithLength:oversize.boolValue ? 8 * 1024 * 1024 + 1 : 1]
        forType:oversize.boolValue ? @"com.speakslow.fixture-large"
                                   : @"org.nspasteboard.ConcealedType"];
    require([p writeObjects:@[ item ]], "could not stage refusal fixture");
    NSInteger count = p.changeCount;
    __block BOOL rejected = NO;
    [d sendText:first
        validate:valid()
        post:^NSString * {
          require(NO, "refusal posted");
          return nil;
        }
        completion:^(NSString *e) {
          rejected = e != nil;
        }];
    require(rejected && !d.pending && p.changeCount == count,
            "protected/oversized board changed");
  }
  clearBoard(p);
  [d sendText:first validate:valid() post:valid() completion:success()];
  waitFor(
      ^BOOL {
        return !d.pending;
      },
      2);
  require(p.pasteboardItems != nil && !p.pasteboardItems.count,
          "empty board not restored");
}
static void lostFocusAndOwnership(NSPasteboard *p) {
  seed(p);
  NSArray *original = contents(p);
  SSPasteboardDelivery *d = delivery(p);
  __block int checks = 0;
  __block BOOL failed = NO;
  [d sendText:first
      validate:^NSString * {
        return ++checks == 3 ? @"focus changed" : nil;
      }
      post:^NSString * {
        require(NO, "changed target received event");
        return nil;
      }
      completion:^(NSString *e) {
        failed = e != nil;
      }];
  require(failed && checks == 3 && !d.pending && [contents(p) isEqual:original],
          "target-change rollback failed");
  checks = 0;
  failed = NO;
  [d sendText:first
      validate:^NSString * {
        if (++checks == 3) {
          clearBoard(p);
          [p setString:@"新的複本" forType:NSPasteboardTypeString];
        }
        return nil;
      }
      post:^NSString * {
        require(NO, "paste posted after ownership lost");
        return nil;
      }
      completion:^(NSString *e) {
        failed = e != nil;
      }];
  require(failed && !d.pending &&
              [[p stringForType:NSPasteboardTypeString] isEqual:@"新的複本"],
          "new owner lost at dispatch");
  seed(p);
  original = contents(p);
  failed = NO;
  [d sendText:first
      validate:valid()
      post:^NSString * {
        return @"event creation failed";
      }
      completion:^(NSString *e) {
        failed = e != nil;
      }];
  require(failed && !d.pending && [contents(p) isEqual:original],
          "failed event did not roll back");
}

static void queuedAfterUserCopy(NSPasteboard *p) {
  seed(p);
  SSPasteboardDelivery *d = delivery(p);
  __block unsigned posts = 0;
  [d sendText:first
        validate:valid()
            post:^NSString * {
              posts++;
              return nil;
            }
      completion:success()];
  [d sendText:second
        validate:valid()
            post:^NSString * {
              posts++;
              return nil;
            }
      completion:success()];
  clearBoard(p);
  [p setString:@"更新過的範例" forType:NSPasteboardTypeString];
  NSArray *expected = contents(p);
  waitFor(
      ^BOOL {
        return posts == 2 && !d.pending;
      },
      4);
  require([contents(p) isEqual:expected],
          "queued paste restored obsolete snapshot");
}

// Deterministic failure injection at the final write boundary.
@interface SSFailedRestore : SSPasteboardDelivery
@end
@implementation SSFailedRestore
- (BOOL)restore:(NSArray<NSPasteboardItem *> *)saved ownership:(NSInteger)ours {
  return NO;
}
@end
static void restoreFailure(NSPasteboard *p) {
  seed(p);
  __block int failures = 0, posts = 0;
  __block BOOL rejected = NO, waited = NO;
  SSPasteboardDelivery *d = [[SSFailedRestore alloc] initWithBoard:p
                                                     restoreFailed:^{
                                                       failures++;
                                                     }];
  [d sendText:first
        validate:valid()
            post:^NSString * {
              posts++;
              return nil;
            }
      completion:success()];
  [d sendText:second
      validate:valid()
      post:^NSString * {
        posts++;
        return nil;
      }
      completion:^(NSString *e) {
        rejected = e != nil;
      }];
  [d whenSettled:^(BOOL ok) {
    waited = !ok;
  }];
  waitFor(
      ^BOOL {
        return !d.pending;
      },
      2);
  require(failures == 1 && posts == 1 && rejected && waited,
          "restore failure lost or next paste posted");
}
@interface Quitter : NSObject <NSApplicationDelegate>
@property NSPasteboard *board;
@property SSPasteboardDelivery *delivery;
@property NSTask *receiver;
@end
@implementation Quitter
- (void)applicationDidFinishLaunching:(NSNotification *)unused {
  self.delivery = delivery(self.board);
  [self.delivery sendText:first
                 validate:valid()
                     post:^NSString * {
                       self.receiver =
                           child(@[ @"--receive", self.board.name, @"1" ]);
                       return nil;
                     }
               completion:success()];
  [NSApp terminate:nil];
}
- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)app {
  require(self.delivery.pending, "quit test missed outstanding paste");
  [self.delivery whenSettled:^(BOOL ok) {
    require(ok, "quit did not restore");
    [app replyToApplicationShouldTerminate:YES];
  }];
  return NSTerminateLater;
}
- (void)applicationWillTerminate:(NSNotification *)note {
  joinChild(self.receiver);
}
@end

// Exercise the same output sequencer as the GUI. Local AppKit text actions
// let us verify content and ordering without posting keys to the user's apps.
typedef NS_ENUM(NSInteger, OutputCase) {
  OutputNormal,
  OutputClipboard,
  OutputBlockedInsert,
  OutputLostFocus,
  OutputCancelled,
  OutputQuit,
  OutputDisabledAfterInsert,
  OutputPasteDisabledAfterInsert,
  OutputReadFailed,
  OutputClipboardChanged,
  OutputUnconsumedPaste,
  OutputMovedCaret,
  OutputReturnFailed
};
static void outputTrial(NSPasteboard *board, NSInteger flags,
                        OutputCase scenario, BOOL expectText, BOOL expectReturn,
                        BOOL expectIssue) {
  NSTextView *field =
      [[NSTextView alloc] initWithFrame:NSMakeRect(0, 0, 280, 100)];
  field.richText = NO;
  SSPasteboardDelivery *d = delivery(board);
  __block NSInteger policy = flags, completions = 0, posts = 0;
  __block NSString *targetIssue = nil, *issue = nil;
  __block BOOL usedClipboard = NO;
  __block NSRange insertedRange = NSMakeRange(NSNotFound, 0);
  __block NSTimeInterval insertedAt = 0;
  SSDeliverDictation(
      ^NSInteger {
        return policy;
      },
      ^NSString * {
        return targetIssue;
      },
      ^(SSOutputCheck validate, SSOutputDone inserted) {
        NSString *failure = validate();
        if (failure || scenario == OutputBlockedInsert) {
          inserted(failure ?: @"insert failed");
          return;
        }
        if (scenario == OutputClipboard || scenario == OutputClipboardChanged ||
            scenario == OutputUnconsumedPaste || scenario == OutputMovedCaret) {
          usedClipboard = YES;
          insertedRange = SSInsertedRange(field.selectedRange, first);
          [d sendText:first
                validate:validate
                    post:^NSString * {
                      if (scenario == OutputUnconsumedPaste)
                        return nil;
                      return
                          [field
                              readSelectionFromPasteboard:board
                                                     type:
                                                         NSPasteboardTypeString]
                              ? nil
                              : @"paste rejected";
                    }
              completion:inserted];
        } else {
          [field insertText:first replacementRange:NSMakeRange(0, 0)];
          inserted(nil);
        }
        insertedAt = NSProcessInfo.processInfo.systemUptime;
        switch (scenario) {
        case OutputLostFocus:
          targetIssue = @"focus changed";
          break;
        case OutputCancelled:
          targetIssue = @"cancelled";
          break;
        case OutputQuit:
          targetIssue = @"quitting";
          break;
        case OutputDisabledAfterInsert:
          policy = SSOutputPaste;
          break;
        case OutputPasteDisabledAfterInsert:
          policy = SSOutputReturn;
          break;
        case OutputReadFailed:
          policy = -1;
          break;
        case OutputMovedCaret:
          field.selectedRange = NSMakeRange(0, 0);
          break;
        case OutputClipboardChanged:
          [board clearContents];
          break;
        default:
          break;
        }
      },
      ^NSString * {
        if (usedClipboard && !d.ownsStagedText)
          return @"clipboard changed";
        if (usedClipboard) {
          NSString *value =
              NSMaxRange(insertedRange) <= field.string.length
                  ? [field.string substringWithRange:insertedRange]
                  : nil;
          if (!SSFieldReceivedText(insertedRange, field.selectedRange, first,
                                   value))
            return @"receipt unavailable";
        }
        if (scenario == OutputReturnFailed)
          return @"event unavailable";
        require([field.string isEqual:first], "Return preceded text");
        require(NSProcessInfo.processInfo.systemUptime - insertedAt >= .095,
                "Return did not wait for insertion");
        [field insertNewline:nil];
        posts++;
        return nil;
      },
      ^(NSString *error) {
        completions++;
        issue = error;
      });
  waitFor(
      ^BOOL {
        return completions > 0 && !d.pending;
      },
      4);
  NSString *expected = !expectText    ? @""
                       : expectReturn ? [first stringByAppendingString:@"\n"]
                                      : first;
  require(completions == 1 && posts == (int)expectReturn &&
              (issue != nil) == expectIssue && [field.string isEqual:expected],
          "unexpected text, Return or completion");
}
// A successful AX call or key post is not evidence of insertion. Simulate
// rejection, delayed acceptance, lost focus and an unsupported readback.
static void receiptTrial(BOOL clipboard, BOOL enter, int confirmation,
                         BOOL lostFocus) {
  __block int writes = 0, reads = 0, returns = 0, completions = 0;
  __block NSString *reported = nil;
  NSInteger flags = SSOutputPaste | (enter ? SSOutputReturn : 0);
  SSDeliverDictation(
      ^NSInteger { return flags; },
      ^NSString * { return lostFocus && reads > 1 ? @"focus lost" : nil; },
      ^(SSOutputCheck validate, SSOutputDone inserted) {
        writes++;
        SSAwaitReceipt(^SSReceipt(NSString **issue) {
          reads++;
          *issue = validate();
          if (*issue || confirmation < 0)
            return SSReceiptUnknown;
          return reads == confirmation ? SSReceiptConfirmed : SSReceiptPending;
        }, clipboard, enter, inserted);
      },
      ^NSString * { returns++; return nil; },
      ^(NSString *issue) { reported = issue; completions++; });
  waitFor(^BOOL { return completions > 0; }, 3);
  BOOL confirmed = confirmation > 0 && !lostFocus;
  require(writes == 1 && completions == 1 && (reported == nil) == confirmed &&
          returns == (enter && confirmed), "unverified delivery or repeated write");
  require(reads == (lostFocus ? 2 : confirmation < 0 ? 1 : confirmation ?: 3),
          "unexpected receipt retry count");
}

static void outputPolicyTrials(NSPasteboard *board) {

  require(SSPreferNativeEditorPaste(@"com.apple.TextEdit", @"AXTextArea", YES),
          "TextEdit did not choose native Paste");
  require(!SSPreferNativeEditorPaste(@"com.apple.TextEdit", @"AXTextArea", NO),
          "TextEdit chose keyboard delivery without keyboard permission");
  require(!SSPreferNativeEditorPaste(@"com.apple.TextEdit", @"AXSecureTextField", YES),
          "secure field must not choose native Paste");
  require(!SSPreferNativeEditorPaste(@"com.example.Other", @"AXTextArea", YES),
          "unverified editor delivery strategy was changed");

  __block int reads = 0, captures = 0;
  __block BOOL current = YES;
  SSRetryComposerFocus(^BOOL { return YES; }, ^id {
    return ++reads == 2 ? @"composer" : nil;
  }, ^(id field) { captures++; });
  SSRetryComposerFocus(^BOOL { return current; }, ^id {
    current = NO; // AX read yielded to another application.
    return @"other";
  }, ^(id field) { require(NO, "accepted stale focus"); });
  waitFor(^BOOL { return captures && !current; }, 1);
  require(reads == 2 && captures == 1, "failed to acquire delayed focus");

  for (NSString *app in @[@"com.stablyai.orca", @"com.tinyspeck.slackmacgap", @"com.openai.codex"]) {
    require(SSElectronComposer(app), "missing Electron focus preparation");
    require(SSPreferNativeEditorPaste(app, @"AXTextField", YES) ==
            ![app isEqualToString:@"com.openai.codex"], "single-line editor route changed");
    require(SSPreferNativeEditorPaste(app, @"AXTextArea", YES),
            "Electron composer did not choose native Paste");
    require(!SSPreferNativeEditorPaste(app, @"AXGroup", YES) &&
            !SSPreferNativeEditorPaste(app, @"AXSecureTextField", YES) &&
            !SSPreferNativeEditorPaste(app, @"AXTextArea", NO),
            "Electron Paste requires a text editor and keyboard permission");
  }
  require(!SSElectronComposer(@"company.thebrowser.Browser") && !SSElectronComposer(nil),
          "unrelated app must not enable Electron accessibility");
  require(!SSPreferNativeEditorPaste(@"company.thebrowser.Browser", @"AXTextArea", YES),
          "Arc must keep the existing delivery route");

  receiptTrial(NO, NO, 0, NO);
  receiptTrial(NO, YES, 0, NO);
  receiptTrial(NO, YES, 1, NO);
  receiptTrial(YES, NO, 0, NO);
  receiptTrial(YES, YES, -1, NO);
  receiptTrial(YES, YES, 3, NO);
  receiptTrial(YES, YES, 3, YES);
  outputTrial(board, 0, OutputNormal, NO, NO, NO);
  outputTrial(board, SSOutputReturn, OutputNormal, NO, NO, NO);
  outputTrial(board, SSOutputPaste, OutputNormal, YES, NO, NO);
  outputTrial(board, -1, OutputNormal, NO, NO, YES);
  NSInteger both = SSOutputReturn | SSOutputPaste;
  outputTrial(board, both, OutputNormal, YES, YES, NO);
  outputTrial(board, both, OutputClipboard, YES, YES, NO);
  outputTrial(board, both, OutputBlockedInsert, NO, NO, YES);
  outputTrial(board, both, OutputLostFocus, YES, NO, YES);
  outputTrial(board, both, OutputCancelled, YES, NO, YES);
  outputTrial(board, both, OutputQuit, YES, NO, YES);
  outputTrial(board, both, OutputDisabledAfterInsert, YES, NO, NO);
  outputTrial(board, both, OutputPasteDisabledAfterInsert, YES, NO, NO);
  outputTrial(board, both, OutputReadFailed, YES, NO, YES);
  outputTrial(board, both, OutputClipboardChanged, YES, NO, YES);
  outputTrial(board, both, OutputUnconsumedPaste, NO, NO, YES);
  outputTrial(board, both, OutputMovedCaret, YES, NO, YES);
  outputTrial(board, both, OutputReturnFailed, YES, NO, YES);
  NSString *mixed = @"A🧋好";
  NSRange inserted = SSInsertedRange(NSMakeRange(3, 1), mixed);
  require(NSEqualRanges(inserted, NSMakeRange(3, 4)), "wrong UTF16 range");
  require(SSFieldReceivedText(inserted, NSMakeRange(7, 0), mixed, mixed),
          "receipt rejected exact text");
  require(!SSFieldReceivedText(inserted, NSMakeRange(7, 0), mixed, @"B🧋好"),
          "wrong text accepted");
  require(!SSFieldReceivedText(inserted, NSMakeRange(7, 1), mixed, mixed),
          "selection changed");
  require(SSInsertedRange(NSMakeRange(NSNotFound, 0), mixed).location ==
              NSNotFound,
          "unknown range accepted");
}

int main(int argc, char **argv) {
  @autoreleasepool {
    [NSApplication sharedApplication];
    [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
    if (argc == 4 && !strcmp(argv[1], "--receive")) {
      receive(named([NSString stringWithUTF8String:argv[2]]),
              atoi(argv[3]) == 1 ? first : second);
      return 0;
    }
    if (argc == 3 && !strcmp(argv[1], "--quit")) {
      Quitter *q = [Quitter new];
      q.board = named([NSString stringWithUTF8String:argv[2]]);
      NSApp.delegate = q;
      [NSApp run];
      return 0;
    }
    require(argc == 1, "invalid test arguments");
    NSPasteboard *p =
        named([prefix stringByAppendingString:NSUUID.UUID.UUIDString]);
    SSPasteboardDelivery *explicitCopy = delivery(p);
    NSInteger initial = p.changeCount;
    require([explicitCopy copyResult:@""] && p.changeCount == initial,
            "empty result replaced board");
    require(![explicitCopy copyResult:first], "explicit result copy failed");
    receive(p, first);
    outputPolicyTrials(p);
    consecutive(p);
    queuedAfterUserCopy(p);
    restoreFailure(p);
    interveningCopy(p);
    queuedCancellation(p);
    rejectionAndEmpty(p);
    lostFocusAndOwnership(p);
    seed(p);
    NSArray *original = contents(p);
    NSTask *quit = child(@[ @"--quit", p.name ]);
    joinChild(quit);
    require([contents(p) isEqual:original], "quit left clipboard modified");
    [p releaseGlobally];
    puts("{\"output_policy_trials\":17,\"receipt_trials\":7,\"explicit_copy_and_empty_guard\":true,"
         "\"queued_user_copy_"
         "restored\":true,\"injected_restore_failure_"
         "reported\":true,\"board\":\"test-only named "
         "pasteboard\",\"ordered_receiver_processes\":2,\"rich_items_"
         "restored\":true,\"new_owner_preserved\":true,\"late_cancel_skipped\":"
         "true,\"focus_rechecked\":true,\"dispatch_ownership_rechecked\":true,"
         "\"empty_board_restored\":true,\"concealed_and_oversize_untouched\":"
         "true,\"post_failure_rolled_back\":true,\"modal_quit_restored_after_"
         "receiver\":true}");
  }
}
