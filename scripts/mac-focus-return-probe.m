#import "../desktop/output_darwin.h"
#import <stdio.h>
#import "../desktop/pasteboard_darwin.h"
int main(void) {
  @autoreleasepool {
    struct { const char *name; NSUInteger start,delivery,current; BOOL field,window,same,expect; } cases[] = {
      {"unchanged editor",7,7,7,YES,YES,YES,YES},
      {"Codex to Orca to original Codex field",7,9,9,YES,YES,YES,YES},
      {"different control after return",7,9,9,YES,YES,NO,NO},
      {"switch during delivery",7,9,11,YES,YES,YES,NO},
      {"unpublished electron editor after return",7,9,9,NO,YES,YES,NO},
      {"no original window after return",7,9,9,YES,NO,YES,NO},
      {"unchanged window-only policy",7,7,7,NO,YES,YES,YES},
      {"different field without app switch",7,7,7,YES,YES,NO,NO},
    };
    for (unsigned i=0;i<sizeof(cases)/sizeof(*cases);i++) {
      typeof(*cases) c=cases[i];
      if (SSDeliveryFocusMatches(c.start,c.delivery,c.current,c.field,c.window,c.same)!=c.expect) {
        fprintf(stderr,"FAIL: %s\n", c.name); return 1;
      }
    }
    NSPasteboard *board = [NSPasteboard pasteboardWithUniqueName];
    SSPasteboardDelivery *delivery = [[SSPasteboardDelivery alloc] initWithBoard:board restoreFailed:^{}];
    NSInteger initial = board.changeCount;
    NSString *sample = @"自動貼上測試：應用程式 A 切換到 B，再回到 A。";
    if ([delivery copyFallback:@"" ifUnchangedSince:initial] || initial != board.changeCount) return 2;
    if (![delivery copyFallback:sample ifUnchangedSince:initial] ||
        ![[board stringForType:NSPasteboardTypeString] isEqual:sample]) return 3;
    [board clearContents]; [board setString:@"user copy" forType:NSPasteboardTypeString];
    if ([delivery copyFallback:sample ifUnchangedSince:initial] ||
        ![[board stringForType:NSPasteboardTypeString] isEqual:@"user copy"]) return 4;
    // Run the actual policy and staging path; the receiver is in-process
    // and consumes only the private board. No events leave this test.
    for (int scenario=0; scenario<3; scenario++) {
      __block BOOL done=NO, rejected=NO;
      __block int posts=0, returns=0;
      __block NSUInteger liveActivation=9;
      SSOutputCheck target=^NSString *{
        return SSDeliveryFocusMatches(7,9,liveActivation,YES,YES,scenario!=1) ? nil : @"denied";
      };
      SSDeliverDictation(^NSInteger{ return SSOutputPaste; }, target,
        ^(SSOutputCheck validate,SSOutputDone inserted){
          if(scenario==2) liveActivation++;
          [delivery sendText:sample validate:validate post:^NSString *{
            posts++; return [[board stringForType:NSPasteboardTypeString] isEqual:sample] ? nil : @"wrong text";
          } completion:inserted];
        }, ^NSString *{returns++;return nil;}, ^(NSString *err){done=YES;rejected=err!=nil;});
      NSDate *deadline=[NSDate dateWithTimeIntervalSinceNow:2];
      while ((!done || delivery.pending) && deadline.timeIntervalSinceNow>0)
        [[NSRunLoop currentRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:.01]];
      if (!done || delivery.pending || returns || posts!=(scenario==0) || rejected!=(scenario!=0)) return 5;
    }
    // A new transcript may replace a pre-existing large board only at
    // the recording's exact change count. Recreate the production limit.
    for (int scenario=0; scenario<4; scenario++) {
      [board clearContents];
      NSPasteboardItem *item=[NSPasteboardItem new];
      [item setData:[NSMutableData dataWithLength:8*1024*1024+1] forType:
        scenario==2 ? @"org.nspasteboard.ConcealedType" : @"com.speakslow.synthetic-large"];
      [board writeObjects:@[item]];
      NSInteger count=board.changeCount;
      __block BOOL done=NO,rejected=NO;
      __block int posts=0;
      [delivery sendText:sample validate:^NSString *{return nil;}
         post:^NSString *{ posts++; if (scenario==3) {
           [board clearContents]; [board setString:@"new copy" forType:NSPasteboardTypeString]; }
           return nil;
         } observeRead:nil retainIfUnchangedSince:@(count-(scenario==1))
         completion:^(NSString *err){done=YES;rejected=err!=nil;}];
      NSDate *deadline=[NSDate dateWithTimeIntervalSinceNow:2];
      while ((!done || delivery.pending) && deadline.timeIntervalSinceNow>0)
        [[NSRunLoop currentRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:.01]];
      if (!done || delivery.pending || posts!=(scenario==0 || scenario==3) ||
          rejected!=(scenario==1 || scenario==2)) return 6;
      if (scenario==0 && ![[board stringForType:NSPasteboardTypeString] isEqual:sample]) return 7;
      if ((scenario==1 || scenario==2) && board.changeCount!=count) return 8;
      if (scenario==3 && ![[board stringForType:NSPasteboardTypeString] isEqual:@"new copy"]) return 9;
    }
    // Normal input stays available for manual paste. Cancellation/empty text
    // before staging and protected clipboard-only fallback leave the board alone.
    for (int scenario=0; scenario<4; scenario++) {
      [board clearContents];
      NSPasteboardItem *item=[NSPasteboardItem new];
      [item setString:@"old copy" forType:NSPasteboardTypeString];
      if (scenario==3) [item setString:@"marker" forType:@"org.nspasteboard.ConcealedType"];
      [board writeObjects:@[item]];
      NSInteger count=board.changeCount;
      __block BOOL done=NO,rejected=NO;
      __block int posts=0;
      if (scenario==3) {
        if ([delivery copyFallback:sample ifUnchangedSince:count] || board.changeCount!=count) return 10;
        continue;
      }
      [delivery sendText:scenario==2?@"":sample validate:^NSString *{return scenario==1?@"cancelled":nil;}
         post:^NSString *{ posts++; return nil; }
         observeRead:nil retainIfUnchangedSince:@(count)
         completion:^(NSString *err){done=YES;rejected=err!=nil;}];
      NSDate *deadline=[NSDate dateWithTimeIntervalSinceNow:2];
      while ((!done || delivery.pending) && deadline.timeIntervalSinceNow>0)
        [[NSRunLoop currentRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:.01]];
      if (!done || delivery.pending || posts!=(scenario==0) || rejected!=(scenario!=0)) return 11;
      if (scenario==0 && ![[board stringForType:NSPasteboardTypeString] isEqual:sample]) return 12;
      if (scenario!=0 && board.changeCount!=count) return 13;
    }
    [board releaseGlobally];
    puts("8 focus guard cases + 3 private clipboard + 3 native delivery + 4 oversized board + 4 retention/cancellation cases passed"); return 0;
  }
}
