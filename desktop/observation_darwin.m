#import "observation_darwin.h"
#import "_cgo_export.h"
#import "output_darwin.h"

@interface SSObservedField : NSObject
@property NSRunningApplication *app;
@property id element;
@property id window;
@property long long generation;
@property NSTimer *timer;
@property NSTimeInterval requestDeadline;
@property BOOL cancelled;
@property NSArray *notifications;
@end
@implementation SSObservedField
@end
static SSObservedField *active;

static BOOL budget(SSObservedField *f, id field) {
  NSTimeInterval remaining = f.requestDeadline - NSProcessInfo.processInfo.systemUptime;
  if (f.cancelled || remaining <= 0) return NO;
  AXUIElementSetMessagingTimeout((__bridge AXUIElementRef)field, MIN(.06, remaining));
  return YES;
}
static id attr(SSObservedField *f, id field, CFStringRef key, AXError *result) {
  if (!budget(f,field)) {
    if (result) *result = kAXErrorCannotComplete;
    return nil;
  }
  CFTypeRef v = NULL;
  AXError err = AXUIElementCopyAttributeValue((__bridge AXUIElementRef)field, key, &v);
  if (result) *result = err;
  return CFBridgingRelease(v);
}
static BOOL absent(AXError e) {
  return e == kAXErrorAttributeUnsupported || e == kAXErrorNoValue;
}
void SSLimitObservation(void *object, double seconds) {
  SSObservedField *f = (__bridge SSObservedField *)object;
  f.requestDeadline = MIN(f.requestDeadline, NSProcessInfo.processInfo.systemUptime + seconds);
}
static BOOL current(SSObservedField *f) {
  if (!f || f.cancelled || !AXIsProcessTrusted() || f.app.terminated ||
      NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier != f.app.processIdentifier)
    return NO;
  id app = CFBridgingRelease(AXUIElementCreateApplication(f.app.processIdentifier));
  id now = attr(f, app, kAXFocusedUIElementAttribute, NULL);
  if (!now || CFGetTypeID((__bridge CFTypeRef)now) != AXUIElementGetTypeID() ||
      ![now isEqual:f.element]) return NO;
  AXUIElementRef field = (__bridge AXUIElementRef)now;
  f.element = now;
  AXError e;
  id window = attr(f, now, kAXWindowAttribute, &e);
  if (e != kAXErrorSuccess || !window || CFGetTypeID((__bridge CFTypeRef)window) != AXUIElementGetTypeID()) return NO;
  if (f.window && ![window isEqual:f.window]) return NO;
  f.window = window;
  NSString *role = attr(f, now, kAXRoleAttribute, &e);
  if (e != kAXErrorSuccess || ![@[@"AXTextField", @"AXTextArea", @"AXComboBox"] containsObject:role ?: @""]) return NO;
  id subrole = attr(f, now, kAXSubroleAttribute, &e);
  if ((!absent(e) && (e != kAXErrorSuccess || ![subrole isKindOfClass:NSString.class])) ||
      [subrole isEqual:@"AXSecureTextField"]) return NO;
  id protected = attr(f, now, CFSTR("AXProtectedContent"), &e);
  if (!absent(e) && (e != kAXErrorSuccess || ![protected isKindOfClass:NSNumber.class] ||
      [protected boolValue])) return NO;
  Boolean writable = false;
  if (budget(f,now) && AXUIElementIsAttributeSettable(field, kAXValueAttribute, &writable) == kAXErrorSuccess && writable) return YES;
  id editable = attr(f, now, CFSTR("AXEditable"), &e);
  return e == kAXErrorSuccess && [editable isKindOfClass:NSNumber.class] && [editable boolValue];
}
int SSObservationPosition(void *object, long long *count, long long *start, long long *length) {
  SSObservedField *f = (__bridge SSObservedField *)object;
  if (!current(f)) return 0;
  id size = attr(f, f.element, kAXNumberOfCharactersAttribute, NULL);
  id selection = attr(f, f.element, kAXSelectedTextRangeAttribute, NULL);
  CFRange r;
  if (![size isKindOfClass:NSNumber.class] || !selection ||
      CFGetTypeID((__bridge CFTypeRef)selection) != AXValueGetTypeID() ||
      !AXValueGetValue((__bridge AXValueRef)selection, kAXValueCFRangeType, &r)) return 0;
  *count = [size longLongValue]; *start = r.location; *length = r.length;
  return 1;
}
char *SSObservationText(void *object, long long start, int length, int *size) {
  SSObservedField *f = (__bridge SSObservedField *)object;
  if (start < 0 || length <= 0 || length > 1000 || !current(f) || !budget(f,f.element)) return NULL;
  CFRange r = CFRangeMake(start, length);
  AXValueRef param = AXValueCreate(kAXValueCFRangeType, &r);
  if (!param) return NULL;
  CFTypeRef raw = NULL;
  AXError e = AXUIElementCopyParameterizedAttributeValue((__bridge AXUIElementRef)f.element,
      kAXStringForRangeParameterizedAttribute, param, &raw);
  CFRelease(param);
  NSString *text = CFBridgingRelease(raw);
  if (e != kAXErrorSuccess || f.cancelled || NSProcessInfo.processInfo.systemUptime >= f.requestDeadline ||
      ![text isKindOfClass:NSString.class] || text.length != length) return NULL;
  NSData *data = [text dataUsingEncoding:NSUTF8StringEncoding];
  if (!data || data.length > 4000) return NULL;
  *size = (int)data.length;
  char *copy = malloc(data.length);
  if (copy) memcpy(copy,data.bytes,data.length);
  return copy;
}

// Token ranges are returned in NSString/AX UTF-16 coordinates.
int SSWordSpans(const char *bytes, int size, int *pairs, int limit) {
  NSString *text = [[NSString alloc] initWithBytes:bytes length:size encoding:NSUTF8StringEncoding];
  if (!text.length || text.length > 1000) return 0;
  CFStringTokenizerRef t = CFStringTokenizerCreate(NULL, (__bridge CFStringRef)text,
      CFRangeMake(0,text.length), kCFStringTokenizerUnitWord, (__bridge CFLocaleRef)[NSLocale localeWithLocaleIdentifier:@"zh_TW"]);
  if (!t) return 0;
  int count = 0;
  while (CFStringTokenizerAdvanceToNextToken(t) != kCFStringTokenizerTokenNone && count < limit) {
    CFRange r = CFStringTokenizerGetCurrentTokenRange(t);
    if (r.location < 0 || r.length <= 0 || NSMaxRange(NSMakeRange(r.location,r.length)) > text.length) break;
    NSString *token = [text substringWithRange:NSMakeRange(r.location,r.length)];
    if ([token rangeOfCharacterFromSet:NSCharacterSet.alphanumericCharacterSet].location == NSNotFound) continue;
    pairs[2*count] = (int)r.location; pairs[2*count+1] = (int)(r.location+r.length); count++;
  }
  CFRelease(t);
  return count;
}
void SSStopCorrection(void) {
  active.cancelled = YES;
  [active.timer invalidate];
  for (id token in active.notifications)
    [NSWorkspace.sharedWorkspace.notificationCenter removeObserver:token];
  active = nil;
  goClearCorrection();
}
void SSStopCorrectionForGeneration(long long gen) {
  if (active.generation == gen) SSStopCorrection();
}
BOOL SSPrepareCorrection(long long gen, NSRunningApplication *app, id element, NSString *text) {
  if (!goDelivery(gen)) return NO;
  SSStopCorrection();
  NSString *bundle = app.bundleIdentifier;
  if (!bundle || !element || !text.length || text.length > 1000 ||
      !goCanObserve(gen,(char *)bundle.UTF8String)) return NO;
  NSInteger flags = goOutputFlags();
  if (flags < 0 || (flags & SSOutputReturn) || !(flags & SSOutputPaste)) return NO;
  NSData *input = [text dataUsingEncoding:NSUTF8StringEncoding];
  if (!input) return NO;
  SSObservedField *field = [SSObservedField new];
  field.app = app; field.element = element; field.generation = gen;
  field.requestDeadline = NSProcessInfo.processInfo.systemUptime + .25;
  if (goStartCorrection(gen,(char *)bundle.UTF8String,(char *)input.bytes,(int)input.length,(__bridge void *)field)) {
    active = field;
    __weak SSObservedField *weakField = field;
    NSNotificationCenter *center = NSWorkspace.sharedWorkspace.notificationCenter;
    NSMutableArray *tokens = [NSMutableArray array];
    for (NSString *name in @[NSWorkspaceDidActivateApplicationNotification, NSWorkspaceWillSleepNotification,
                              NSWorkspaceSessionDidResignActiveNotification]) {
      [tokens addObject:[center addObserverForName:name object:nil queue:NSOperationQueue.mainQueue usingBlock:^(NSNotification *note) {
        SSObservedField *observed = weakField;
        if (!observed || observed != active) return;
        NSRunningApplication *front = note.userInfo[NSWorkspaceApplicationKey];
        if (![note.name isEqual:NSWorkspaceDidActivateApplicationNotification] ||
            front.processIdentifier != observed.app.processIdentifier) SSStopCorrection();
      }]];
    }
    field.notifications = tokens;
  }
  return YES;
}
static void sample(SSObservedField *f) {
  if (active != f || !f) return;
  f.requestDeadline = NSProcessInfo.processInfo.systemUptime + .25;
  BOOL keep = goSampleCorrection(f.generation,(__bridge void *)f);
  if (active != f) return;
  if (!keep) {
    SSStopCorrection();
    return;
  }
  __weak SSObservedField *weakField = f;
  f.timer = [NSTimer timerWithTimeInterval:.25 repeats:NO block:^(NSTimer *unused){
    sample(weakField);
  }];
  [NSRunLoop.mainRunLoop addTimer:f.timer forMode:NSRunLoopCommonModes];
}
void SSConfirmCorrection(long long gen, BOOL asynchronous) {
  if (!active || active.generation != gen) return;
  if (asynchronous) {
    __weak SSObservedField *field = active;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW,100*NSEC_PER_MSEC),dispatch_get_main_queue(),^{ sample(field); });
  } else sample(active);
}
