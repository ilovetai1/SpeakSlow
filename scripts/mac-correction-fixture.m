// A private, synthetic NSTextView. The Go test reads its AppKit accessibility
// ranges on demand. This fixture never targets a running application.
#import <AppKit/AppKit.h>
#include <stdio.h>
int main(void) {
  @autoreleasepool {
    [NSApplication sharedApplication];
    NSTextView *view = [[NSTextView alloc] initWithFrame:NSMakeRect(0,0,360,120)];
    view.richText = NO;
    view.string = @"🍊 前文，舊詞。結尾";
    view.selectedRange = [view.string rangeOfString:@"舊詞"];
    char line[96];
    while (fgets(line,sizeof(line),stdin)) {
      @autoreleasepool {
        id result = nil;
        if (!strcmp(line,"position\n")) {
          NSRange r = view.accessibilitySelectedTextRange;
          result = @{@"Count":@(view.accessibilityNumberOfCharacters),@"Start":@(r.location),@"Length":@(r.length)};
        } else if (!strcmp(line,"insert\n")) {
          [view insertText:@"這是語音測試。" replacementRange:view.selectedRange];
          result = @YES;
        } else if (!strcmp(line,"edit\n")) {
          view.selectedRange = [view.string rangeOfString:@"測試"];
          [view insertText:@"驗證" replacementRange:view.selectedRange];
          result = @YES;
        } else {
          int start,length;
          if (sscanf(line,"range %d %d",&start,&length)!=2 || start<0 || length<0 || length>1000 ||
              start+length>view.accessibilityNumberOfCharacters) return 2;
          result = [view accessibilityStringForRange:NSMakeRange(start,length)];
        }
        if (!result) return 3;
        NSData *data = [NSJSONSerialization dataWithJSONObject:result options:NSJSONWritingFragmentsAllowed error:nil];
        if (!data) return 4;
        fwrite(data.bytes,1,data.length,stdout); fputc('\n',stdout); fflush(stdout);
      }
    }
  }
  return 0;
}
