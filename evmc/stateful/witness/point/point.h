#ifndef GUILLOTINE_WITNESS_POINT_H
#define GUILLOTINE_WITNESS_POINT_H
// Return -1 to run the client verifier, 0/1 for Guillotine's result or
// 2/3 to check the client against Guillotine's false/true result.
int witness_point_query(const unsigned char *commitment, const unsigned char *z,
                        const unsigned char *y, const unsigned char *proof);
void witness_point_record(int request, int valid);
void witness_point_report(void);
#endif
