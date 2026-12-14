#import "microphone_darwin.h"

BOOL SSPrepareMicrophone(NSString *preferred, BOOL (^prepare)(NSString *uid),
                         BOOL *usedDefaultFallback) {
  *usedDefaultFallback = NO;
  if (preferred.length && prepare(preferred))
    return YES;
  if (!prepare(@""))
    return NO;
  *usedDefaultFallback = preferred.length > 0;
  return YES;
}
